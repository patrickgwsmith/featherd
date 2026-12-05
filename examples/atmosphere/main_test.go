package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// featherdBin is featherd built from the repository root, run with SigV4
// on, so atmosphere-sync's requests are checked against what it enforces.
var featherdBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "atmosphere-sync-test")
	if err != nil {
		log.Fatal(err)
	}
	featherdBin = filepath.Join(dir, "featherd")
	build := exec.Command("go", "build", "-o", featherdBin, ".")
	build.Dir = filepath.Join("..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		log.Fatalf("building featherd: %v\n%s", err, out)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

const (
	testKeyID  = "atmosphere-sync"
	testSecret = "0123456789abcdef0123456789abcdef"
)

func startFeatherd(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command(featherdBin, "--addr", addr, "--dir", t.TempDir())
	cmd.Env = append(os.Environ(), "FEATHERD_AUTH=sigv4",
		"FEATHERD_ACCESS_KEY_ID="+testKeyID, "FEATHERD_SECRET_ACCESS_KEY="+testSecret)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for range 100 {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			return "http://" + addr
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("featherd didn't start")
	return ""
}

// fakeWeb serves the four files by host and path, honouring
// If-None-Match and If-Modified-Since as the real servers do.
type fakeWeb struct {
	mu      sync.Mutex
	files   map[string]*file // host + path
	got     map[string][]http.Header
	onFetch func(hostPath string)
}

type file struct {
	body, etag, lastModified string
	status                   int // 0 for 200
}

func (w *fakeWeb) set(src, body, etag string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.files[hostPath(src)] = &file{body: body, etag: etag, lastModified: "Tue, 10 Nov 2026 13:53:24 GMT"}
}

func (w *fakeWeb) fail(src string, status int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.files[hostPath(src)].status = status
}

func (w *fakeWeb) requests(src string) []http.Header {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.got[hostPath(src)]
}

func hostPath(name string) string {
	for _, s := range defaultSources {
		if s.Name == name {
			u, _ := url.Parse(s.URL)
			return u.Host + u.Path
		}
	}
	panic(name)
}

func (w *fakeWeb) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	hp := strings.TrimPrefix(r.URL.Path, "/web/")
	if w.onFetch != nil {
		w.onFetch(hp)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.got[hp] = append(w.got[hp], r.Header.Clone())
	f, ok := w.files[hp]
	if !ok {
		http.NotFound(rw, r)
		return
	}
	if f.status != 0 {
		http.Error(rw, "<html>down</html>", f.status)
		return
	}
	if inm := r.Header.Get("If-None-Match"); inm != "" && inm == f.etag {
		rw.WriteHeader(http.StatusNotModified)
		return
	}
	if f.etag != "" {
		rw.Header().Set("ETag", f.etag)
	}
	rw.Header().Set("Last-Modified", f.lastModified)
	rw.Header().Set("Content-Type", "text/csv")
	io.WriteString(rw, f.body)
}

// webTransport sends every request to the fake, under /web/<host><path>.
type webTransport struct{ base *url.URL }

func (t webTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	u := *r.URL
	u.Path = "/web/" + u.Host + u.Path
	u.RawPath = ""
	u.Scheme, u.Host = t.base.Scheme, t.base.Host
	r.URL, r.Host = &u, ""
	return http.DefaultTransport.RoundTrip(r)
}

type testEnv struct {
	s   *syncer
	web *fakeWeb
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	endpoint := startFeatherd(t)
	web := &fakeWeb{files: map[string]*file{}, got: map[string][]http.Header{}}
	srv := httptest.NewServer(web)
	t.Cleanup(srv.Close)
	s, err := newSyncer(func(k string) string {
		return map[string]string{"FEATHERD": endpoint, "AWS_ACCESS_KEY_ID": testKeyID, "AWS_SECRET_ACCESS_KEY": testSecret}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse(srv.URL)
	s.web = &http.Client{Transport: webTransport{base}}
	s.now = func() time.Time { return time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC) }
	s.log = log.New(io.Discard, "", 0)
	web.set("gistemp", gistempCSV(1.19), `"g1"`)
	web.set("noaa-co2", noaaCSV("deseasonalized", 315), `"c1"`)
	web.set("noaa-ch4", noaaCSV("trend", 1640), `"m1"`)
	web.set("owid-co2", owidCSV(), `W/"o1"`)
	return &testEnv{s: s, web: web}
}

func (e *testEnv) sync(t *testing.T) result {
	t.Helper()
	res, err := e.s.sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (e *testEnv) get(t *testing.T, key string) *s3Response {
	t.Helper()
	resp, err := e.s.s3.get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func (e *testEnv) del(t *testing.T, key string) {
	t.Helper()
	resp, err := e.s.s3.do(context.Background(), http.MethodDelete, key, nil, nil, nil)
	if err != nil || resp.status != http.StatusNoContent {
		t.Fatalf("DELETE %s: %v %+v", key, err, resp)
	}
}

func (e *testEnv) state(t *testing.T) state {
	t.Helper()
	var st state
	resp := e.get(t, stateKey)
	if resp.status != http.StatusOK {
		t.Fatalf("%s: HTTP %d", stateKey, resp.status)
	}
	if err := json.Unmarshal(resp.body, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func refKeyOf(name string) string {
	for _, s := range defaultSources {
		if s.Name == name {
			return s.refKey()
		}
	}
	panic(name)
}

// The fixtures: enough rows to pass minRows, ending in known values.

func gistempCSV(last float64) string {
	var b strings.Builder
	b.WriteString("Land-Ocean: Global Means\nYear,Jan,Feb,Mar,Apr,May,Jun,Jul,Aug,Sep,Oct,Nov,Dec,J-D,D-N,DJF,MAM,JJA,SON\n")
	for y := 1880; y <= 2025; y++ {
		v := float64(y-1950) / 100
		if y == 2025 {
			v = last
		}
		fmt.Fprintf(&b, "%d", y)
		for range 12 {
			fmt.Fprintf(&b, ",%.2f", v)
		}
		fmt.Fprintf(&b, ",%.2f,***,***,***,***,***\n", v)
	}
	b.WriteString("2026,1.08,1.23,1.30,1.16,1.13,1.18,1.24,1.42,1.39,1.55,***,***,***,***,1.12,1.20,1.28,***\n")
	return b.String()
}

func noaaCSV(trendCol string, start float64) string {
	var b strings.Builder
	b.WriteString("# NOAA GML\n# -99.99 is missing\n")
	fmt.Fprintf(&b, "year,month,decimal,average,%s,unc\n\n", trendCol)
	v := start
	for y := 1983; y <= 2026; y++ {
		for m := 1; m <= 12; m++ {
			if y == 2026 && m > 10 {
				break
			}
			avg := fmt.Sprintf("%.2f", v)
			if y == 1990 && m == 6 {
				avg = "-99.99"
			}
			fmt.Fprintf(&b, "%d,%d,%.4f,%s,%.2f,-9.99\n", y, m, monthX(y, m), avg, v+1)
			v += 0.25
		}
	}
	return b.String()
}

func owidCSV() string {
	var b strings.Builder
	b.WriteString("country,year,iso_code,population,co2,co2_per_capita,methane,share_global_co2\n")
	for y := 1850; y <= 2025; y++ {
		methane := fmt.Sprintf("%d", 1000+y-1850)
		if y == 2025 {
			methane = ""
		}
		fmt.Fprintf(&b, "World,%d,,,%d,,%s,100\n", y, 200*(y-1849), methane)
	}
	b.WriteString("Asia,2025,,,20000,,,50\n")
	b.WriteString("Atlantis,2024,ATL,,1,1,7,0.1\n")
	b.WriteString("Atlantis,2025,ATL,,1200,9.5,,3.4\n")
	b.WriteString(`"Big <b>Land</b>, Rep.",2024,BIG,,1,1,1234.5,0.1` + "\n")
	b.WriteString(`"Big <b>Land</b>, Rep.",2025,BIG,,30000.4,12.25,,40` + "\n")
	b.WriteString("Nowhere,2025,NOW,,,,,\n")
	return b.String()
}

func TestSyncStoresThenRevalidates(t *testing.T) {
	e := newTestEnv(t)
	res := e.sync(t)
	if len(res.stored) != 4 || !res.view || len(res.failed) != 0 {
		t.Fatalf("first sync: %v", res)
	}
	for _, name := range []string{"gistemp", "noaa-co2", "noaa-ch4", "owid-co2"} {
		got := e.get(t, refKeyOf(name))
		e.web.mu.Lock()
		want := e.web.files[hostPath(name)].body
		e.web.mu.Unlock()
		if got.status != http.StatusOK || string(got.body) != want {
			t.Errorf("%s: stored %d bytes, HTTP %d; want the file as served", refKeyOf(name), len(got.body), got.status)
		}
		if got.etag != `"`+sha256Hex([]byte(want))+`"` {
			t.Errorf("%s: ETag %s", name, got.etag)
		}
	}
	st := e.state(t)
	if g := st.Sources["gistemp"]; g.ETag != `"g1"` || g.LastModified == "" || g.SHA256 == "" || g.Stored.IsZero() {
		t.Errorf("state: %+v", g)
	}
	if o := st.Sources["owid-co2"]; o.ETag != `W/"o1"` {
		t.Errorf("weak ETag not kept: %+v", o)
	}

	page := e.get(t, viewKey)
	for _, want := range []string{
		"+1.19 °C",                          // 2025's annual mean
		"Oct 2026",                          // the newest month
		"Big &lt;b&gt;Land&lt;/b&gt;, Rep.", // escaped, and first by CO₂
		"30\u202f000",                       // grouped
		"<td>1\u202f235</td>",               // its methane in 2024, the newest methane year
		"Largest CO₂ emitters, 2025",
		"Methane, 2024, Mt CO₂e",
		"refs/data.giss.nasa.gov/gistemp/tabledata_v4/GLB.Ts&#43;dSST.csv",
	} {
		if !strings.Contains(string(page.body), want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, bad := range []string{"<b>Land", "Asia", "Nowhere"} {
		if strings.Contains(string(page.body), bad) {
			t.Errorf("page has %q", bad)
		}
	}
	if i, j := strings.Index(string(page.body), "Big &lt;b&gt;"), strings.Index(string(page.body), "Atlantis"); i < 0 || j < 0 || i > j {
		t.Error("emitters not in order of CO₂")
	}
	stateBefore := e.get(t, stateKey).etag

	res = e.sync(t)
	if len(res.unchanged) != 4 || len(res.stored) != 0 || res.view {
		t.Fatalf("second sync: %v", res)
	}
	if got := e.get(t, stateKey).etag; got != stateBefore {
		t.Error("an up-to-date run rewrote mut/sources")
	}
	h := e.web.requests("gistemp")
	if len(h) != 2 || h[0].Get("If-None-Match") != "" || h[1].Get("If-None-Match") != `"g1"` || h[1].Get("If-Modified-Since") == "" {
		t.Errorf("gistemp requests: %v", h)
	}
}

func TestChangedSourceRedrawsThePage(t *testing.T) {
	e := newTestEnv(t)
	e.sync(t)
	e.web.set("gistemp", gistempCSV(1.31), `"g2"`)
	res := e.sync(t)
	if strings.Join(res.stored, ",") != "gistemp" || len(res.unchanged) != 3 || !res.view {
		t.Fatalf("sync: %v", res)
	}
	if page := e.get(t, viewKey); !strings.Contains(string(page.body), "+1.31 °C") {
		t.Error("page not redrawn with the new value")
	}
	if st := e.state(t); st.Sources["gistemp"].ETag != `"g2"` {
		t.Errorf("state: %+v", st.Sources["gistemp"])
	}

	// New validators on the same bytes: nothing stored, the state moves.
	e.web.set("gistemp", gistempCSV(1.31), `"g3"`)
	res = e.sync(t)
	if strings.Join(res.same, ",") != "gistemp" || len(res.stored) != 0 || res.view {
		t.Fatalf("same bytes: %v", res)
	}
	if st := e.state(t); st.Sources["gistemp"].ETag != `"g3"` {
		t.Errorf("state: %+v", st.Sources["gistemp"])
	}
}

func TestFailedAndBrokenSourcesAreLeftOut(t *testing.T) {
	e := newTestEnv(t)
	e.web.fail("owid-co2", http.StatusBadGateway)
	e.web.set("noaa-ch4", "<html>maintenance</html>", `"x"`)
	res := e.sync(t)
	if len(res.stored) != 2 || strings.Join(res.failed, ",") != "noaa-ch4,owid-co2" || !res.view {
		t.Fatalf("sync: %v", res)
	}
	for _, name := range []string{"noaa-ch4", "owid-co2"} {
		if got := e.get(t, refKeyOf(name)); got.status != http.StatusNotFound {
			t.Errorf("%s stored", name)
		}
		if _, ok := e.state(t).Sources[name]; ok {
			t.Errorf("%s in the state", name)
		}
	}
	page := string(e.get(t, viewKey).body)
	if strings.Count(page, "not stored yet") != 2 || strings.Contains(page, "Largest CO₂ emitters") {
		t.Error("page doesn't leave out the missing sources")
	}

	e.web.set("noaa-ch4", noaaCSV("trend", 1640), `"m1"`)
	e.web.set("owid-co2", owidCSV(), `W/"o1"`)
	res = e.sync(t)
	if strings.Join(res.stored, ",") != "noaa-ch4,owid-co2" || len(res.unchanged) != 2 || !res.view {
		t.Fatalf("retry: %v", res)
	}
	if h := e.web.requests("owid-co2"); h[len(h)-1].Get("If-None-Match") != "" {
		t.Error("validators sent for a file that was never stored")
	}
	if page := string(e.get(t, viewKey).body); !strings.Contains(page, "Largest CO₂ emitters") || strings.Contains(page, "not stored yet") {
		t.Error("page not complete after the retry")
	}
}

func TestEverySourceFailing(t *testing.T) {
	e := newTestEnv(t)
	for _, s := range defaultSources {
		e.web.fail(s.Name, http.StatusServiceUnavailable)
	}
	if _, err := e.s.sync(context.Background()); err == nil || !strings.Contains(err.Error(), "every source failed") {
		t.Fatalf("err = %v", err)
	}
	if got := e.get(t, stateKey); got.status != http.StatusNotFound {
		t.Error("state written")
	}
	if got := e.get(t, viewKey); got.status != http.StatusNotFound {
		t.Error("page written")
	}
}

func TestMissingPageIsRedrawn(t *testing.T) {
	e := newTestEnv(t)
	e.sync(t)
	e.del(t, viewKey)
	res := e.sync(t)
	if len(res.unchanged) != 4 || !res.view {
		t.Fatalf("sync: %v", res)
	}
	if page := string(e.get(t, viewKey).body); !strings.Contains(page, "+1.19 °C") || !strings.Contains(page, "Big &lt;b&gt;") {
		t.Error("page not drawn from the copies in the bucket")
	}
}

func TestMissingCopyIsRefetched(t *testing.T) {
	e := newTestEnv(t)
	e.sync(t)
	e.del(t, refKeyOf("noaa-co2"))
	e.del(t, viewKey)
	res := e.sync(t)
	if strings.Join(res.refetch, ",") != "noaa-co2" || !res.view {
		t.Fatalf("sync: %v", res)
	}
	if _, ok := e.state(t).Sources["noaa-co2"]; ok {
		t.Fatal("noaa-co2 still in the state")
	}
	res = e.sync(t)
	if strings.Join(res.stored, ",") != "noaa-co2" || !res.view {
		t.Fatalf("refetch: %v", res)
	}
	if got := e.get(t, refKeyOf("noaa-co2")); got.status != http.StatusOK {
		t.Error("not stored again")
	}
}

func TestRacingSyncers(t *testing.T) {
	e := newTestEnv(t)
	e.sync(t)
	e.web.set("gistemp", gistempCSV(1.31), `"g2"`)
	// Another syncer writes mut/sources while this one fetches.
	e.web.onFetch = func(hp string) {
		if hp == hostPath("gistemp") {
			e.s.s3.put(context.Background(), stateKey, "application/json", []byte(`{"sources":{}}`), "", "")
		}
	}
	_, err := e.s.sync(context.Background())
	if err == nil || !strings.Contains(err.Error(), "another sync") {
		t.Fatalf("err = %v", err)
	}
	if got := e.get(t, refKeyOf("gistemp")); !strings.Contains(string(got.body), "1.31") {
		t.Error("file not stored before the state")
	}
}
