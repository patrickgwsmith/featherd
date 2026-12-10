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
// on, so hydrosphere-sync's requests are checked against what it enforces.
var featherdBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "hydrosphere-sync-test")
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
	testKeyID  = "hydrosphere-sync"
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

// fakeWeb serves the files by host and path, honouring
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

// set serves body for src. With no ETag it has no Last-Modified either,
// as USGS's file doesn't.
func (w *fakeWeb) set(src, body, etag string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f := &file{body: body, etag: etag}
	if etag != "" {
		f.lastModified = "Tue, 10 Nov 2026 13:53:24 GMT"
	}
	w.files[hostPath(src)] = f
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
	if f.lastModified != "" {
		rw.Header().Set("Last-Modified", f.lastModified)
	}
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
	s.now = func() time.Time { return time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC) }
	s.log = log.New(io.Discard, "", 0)
	web.set("noaa-gmsl", lsaCSV(101), `"l1"`)
	web.set("psmsl-sydney", psmslData(), "")
	web.set("hadsst", hadsstCSV(0.84), `"h1"`)
	web.set("ohc-700", ohcDat(1955, 22.845), `"o7"`)
	web.set("ohc-2000", ohcDat(2005, 32.533), `"o2"`)
	web.set("hot-co2", hotTxt(), `"p1"`)
	web.set("nsidc-north", nsidcCSV(10.11), `"n1"`)
	web.set("nsidc-south", nsidcCSV(11.31), `"s1"`)
	web.set("usgs-mississippi", usgsRDB("00:45:12", 134000), "")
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

func names() []string {
	var out []string
	for _, s := range defaultSources {
		out = append(out, s.Name)
	}
	return out
}

// The fixtures: each in its publisher's format, with enough rows to pass
// its parser's minimum and known values at the end.

// lsaCSV has a cycle every ten days from 1993 to February 2025, rising
// 3 mm a year, with Jason-1 overlapping TOPEX for 2002; 1993 is at 0 and
// 2024, the newest full year, at rise.
func lsaCSV(rise float64) string {
	var b strings.Builder
	b.WriteString("#title = mean sea level anomaly global ocean (Annual signals removed)\n#trend = 3.11 mm/year (no glacial isostatic adjustment correction)\n")
	b.WriteString("year,TOPEX/Poseidon,Jason-1,Jason-2,Jason-3,Sentinel-6MF\n")
	for x := 1993.01; x < 2025.15; x += 10.0 / 365.25 {
		v := (x - 1993) * 3
		switch int(x) {
		case 1993:
			v = 0
		case 2024:
			v = rise
		}
		switch {
		case x < 2002:
			fmt.Fprintf(&b, "%.5f,%.2f,,,,\n", x, v)
		case x < 2003:
			fmt.Fprintf(&b, "%.5f,%.2f,%.2f,,,\n", x, v-1, v+1)
		default:
			fmt.Fprintf(&b, "%.5f,,,,,%.2f\n", x, v)
		}
	}
	return b.String()
}

// psmslData runs from June 1914 to January 2025 at 7000 mm plus a
// millimetre a year, but 2024 at 7100, with a missing month and a
// flagged one.
func psmslData() string {
	var b strings.Builder
	for y := 1914; y <= 2025; y++ {
		for m := 1; m <= 12; m++ {
			if y == 1914 && m < 6 || y == 2025 && m > 1 {
				continue
			}
			v, flag := 7000+(y-1914), "000"
			if y == 2024 {
				v = 7100
			}
			switch {
			case y == 1950 && m == 3:
				v = -99999
			case y == 1960 && m == 4:
				v, flag = 1, "001"
			}
			fmt.Fprintf(&b, "%11.4f;%6d;%2d;%s\n", float64(y)+(float64(m)-0.5)/12, v, 0, flag)
		}
	}
	return b.String()
}

func hadsstCSV(y2025 float64) string {
	var b strings.Builder
	b.WriteString("year,month,anomaly,total_uncertainty\n")
	for y := 1850; y <= 2026; y++ {
		for m := 1; m <= 12; m++ {
			if y == 2026 && m > 10 {
				break
			}
			v := float64(y-1950) / 200
			if y == 2025 {
				v = y2025
			}
			if y == 2026 && m == 10 {
				v = 1.21
			}
			fmt.Fprintf(&b, "%d,%d,%.6f,0.03\n", y, m, v)
		}
	}
	return b.String()
}

func ohcDat(from int, last float64) string {
	var b strings.Builder
	b.WriteString("    YEAR      WO    WOse      NH    NHse      SH    SHse\n")
	for y := from; y <= 2025; y++ {
		v := float64(y-2000) / 2
		if y == 2024 {
			v = last - 2.2
		}
		if y == 2025 {
			v = last
		}
		fmt.Fprintf(&b, "%d.500 %7.3f   0.500   1.000   0.100   1.000   0.100\n", y, v)
	}
	return b.String()
}

// hotTxt has a cruise a month from November 1988 to December 2024, pH
// falling 0.002 a year from 8.11, pCO₂ rising 2 µatm a year from 330, and
// a cruise with neither.
func hotTxt() string {
	var b strings.Builder
	b.WriteString("HOT_surface_CO2.txt\t\t\nHawaii Ocean Time-series surface CO2 system data product\t\t\n\t\t\n")
	b.WriteString("cruise\tdays\tdate\ttemp\tpHmeas_insitu\tpHcalc_insitu\tpCO2calc_insitu\tnotes\n")
	n := 0
	for y := 1988; y <= 2024; y++ {
		for m := 1; m <= 12; m++ {
			if y == 1988 && m < 11 {
				continue
			}
			n++
			dt := time.Date(y, time.Month(m), 15, 0, 0, 0, 0, time.UTC)
			k := float64(y-1988) + float64(m-1)/12
			ph, pco2 := fmt.Sprintf("%.4f", 8.11-0.002*k), fmt.Sprintf("%.1f", 330+2*k)
			if y == 2000 && m == 5 {
				ph, pco2 = "-999", "-999"
			}
			fmt.Fprintf(&b, "%d\t%d\t%s\t25.1\t-999\t%s\t%s\tabc\n", n, n*30, dt.Format("2-Jan-06"), ph, pco2)
		}
	}
	return b.String()
}

// nsidcCSV runs from 26 October 1978 to 5 December 2026, every other day
// until August 1987, with most of January 1988 missing, at 12 M km² but
// 2012's 15 September at 3.34 and the last day at last.
func nsidcCSV(last float64) string {
	var b strings.Builder
	b.WriteString("Year, Month, Day,     Extent,    Missing, Source Data\n")
	b.WriteString("YYYY,    MM,  DD, 10^6 sq km, 10^6 sq km, Source data product web sites: http://nsidc.org/data/nsidc-0081.html\n")
	end := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	for d := time.Date(1978, 10, 26, 0, 0, 0, 0, time.UTC); !d.After(end); {
		v := 12.0
		switch {
		case d.Equal(end):
			v = last
		case d.Equal(time.Date(2012, 9, 15, 0, 0, 0, 0, time.UTC)):
			v = 3.34
		}
		if !(d.Year() == 1988 && d.Month() == 1 && d.Day() < 13) {
			fmt.Fprintf(&b, "%d,    %02d,  %02d,     %6.3f,      0.000,\"['/a/%s.bin', '/b/%s.bin']\"\n", d.Year(), d.Month(), d.Day(), v, d.Format("20060102"), d.Format("20060102"))
		}
		if d.Before(time.Date(1987, 8, 20, 0, 0, 0, 0, time.UTC)) {
			d = d.AddDate(0, 0, 2)
		} else {
			d = d.AddDate(0, 0, 1)
		}
	}
	return b.String()
}

// usgsRDB runs daily from 1990 to 5 December 2026 at 100 000 ft³/s, with
// a day of "Ice", and the last day at last.
func usgsRDB(retrieved string, last int) string {
	var b strings.Builder
	b.WriteString("# ------- WARNING -------\n#\n# retrieved: 2026-12-07 " + retrieved + " -05:00\t(natwebcaas01)\n#\n")
	b.WriteString("agency_cd\tsite_no\tdatetime\t75971_00060_00003\t75971_00060_00003_cd\n5s\t15s\t20d\t14n\t10s\n")
	end := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	for d := time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC); !d.After(end); d = d.AddDate(0, 0, 1) {
		v := "100000"
		switch {
		case d.Equal(end):
			v = fmt.Sprint(last)
		case d.Equal(time.Date(2001, 1, 9, 0, 0, 0, 0, time.UTC)):
			v = "Ice"
		}
		fmt.Fprintf(&b, "USGS\t07010000\t%s\t%s\tA\n", d.Format("2006-01-02"), v)
	}
	return b.String()
}

func TestSyncStoresThenRevalidates(t *testing.T) {
	e := newTestEnv(t)
	all := len(defaultSources)
	res := e.sync(t)
	if len(res.stored) != all || !res.view || len(res.failed) != 0 {
		t.Fatalf("first sync: %v", res)
	}
	for _, name := range names() {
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
	if k := refKeyOf("usgs-mississippi"); k != "refs/waterservices.usgs.gov/nwis/dv/07010000-00060-00003.rdb" {
		t.Errorf("USGS stored as %s", k)
	}
	st := e.state(t)
	if g := st.Sources["hadsst"]; g.ETag != `"h1"` || g.LastModified == "" || g.SHA256 == "" || g.Stored.IsZero() || g.Content != "" {
		t.Errorf("state: %+v", g)
	}
	if u := st.Sources["usgs-mississippi"]; u.ETag != "" || u.LastModified != "" || u.Content == "" {
		t.Errorf("USGS state: %+v", u)
	}

	page := string(e.get(t, viewKey).body)
	for _, want := range []string{
		"Global sea level, 1993 to 2024", "+101 mm", "NOAA&#39;s trend 3.11 mm a year",
		"Sea level at Sydney, 2024", // 2025 has one month
		"Sea surface temperature, 2025", "+0.84 °C", "Oct 2026", "+1.21 °C",
		"Ocean heat, 0–2000 m, 2025", "+325 ZJ", "&#43;22 ZJ on 2024",
		"Ocean pH at Station ALOHA, Dec 2024", "−0.020 a decade since 1988",
		"Seawater CO₂ at ALOHA, Dec 2024", "&#43;2.00 µatm a year",
		"Arctic sea ice, 5 Dec 2026", "10.11 M km²", "−1.89 M km² against 1981–2010", "record low 3.34 M km² in 2012",
		"Antarctic sea ice, 5 Dec 2026", "11.31 M km²",
		"The Mississippi at St. Louis, 5 Dec 2026", "3\u202f794 m³/s", "134% of the median for the date since 1990",
		"Yearly, 2025: 12.00 M km²", // 2026 isn't over
		"refs/psmsl.org/data/obtaining/rlr.monthly.data/196.rlrdata",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, bad := range []string{"Yearly, 2026", "not stored yet"} {
		if strings.Contains(page, bad) {
			t.Errorf("page has %q", bad)
		}
	}
	stateBefore := e.get(t, stateKey).etag

	// USGS sends the file again, with a new "# retrieved:" line.
	e.web.set("usgs-mississippi", usgsRDB("03:12:00", 134000), "")
	res = e.sync(t)
	if len(res.unchanged) != all-2 || strings.Join(res.same, ",") != "psmsl-sydney,usgs-mississippi" || len(res.stored) != 0 || res.view {
		t.Fatalf("second sync: %v", res)
	}
	if got := e.get(t, stateKey).etag; got != stateBefore {
		t.Error("an up-to-date run rewrote mut/sources")
	}
	if got := e.get(t, refKeyOf("usgs-mississippi")); !strings.Contains(string(got.body), "00:45:12") {
		t.Error("USGS's copy replaced for a new retrieval time")
	}
	h := e.web.requests("hadsst")
	if len(h) != 2 || h[0].Get("If-None-Match") != "" || h[1].Get("If-None-Match") != `"h1"` || h[1].Get("If-Modified-Since") == "" {
		t.Errorf("hadsst requests: %v", h)
	}

	// A new day from USGS is stored.
	e.web.set("usgs-mississippi", usgsRDB("06:00:00", 120000), "")
	res = e.sync(t)
	if strings.Join(res.stored, ",") != "usgs-mississippi" || !res.view {
		t.Fatalf("third sync: %v", res)
	}
	if page := string(e.get(t, viewKey).body); !strings.Contains(page, "3\u202f398 m³/s") {
		t.Error("page not redrawn with USGS's new value")
	}
}

func TestChangedSourceRedrawsThePage(t *testing.T) {
	e := newTestEnv(t)
	e.sync(t)
	e.web.set("hadsst", hadsstCSV(0.91), `"h2"`)
	res := e.sync(t)
	if strings.Join(res.stored, ",") != "hadsst" || !res.view {
		t.Fatalf("sync: %v", res)
	}
	if page := e.get(t, viewKey); !strings.Contains(string(page.body), "+0.91 °C") {
		t.Error("page not redrawn with the new value")
	}
	if st := e.state(t); st.Sources["hadsst"].ETag != `"h2"` {
		t.Errorf("state: %+v", st.Sources["hadsst"])
	}

	// New validators on the same bytes: nothing stored, the state moves.
	e.web.set("hadsst", hadsstCSV(0.91), `"h3"`)
	res = e.sync(t)
	if !strings.Contains(strings.Join(res.same, ","), "hadsst") || len(res.stored) != 0 || res.view {
		t.Fatalf("same bytes: %v", res)
	}
	if st := e.state(t); st.Sources["hadsst"].ETag != `"h3"` {
		t.Errorf("state: %+v", st.Sources["hadsst"])
	}
}

func TestFailedAndBrokenSourcesAreLeftOut(t *testing.T) {
	e := newTestEnv(t)
	e.web.fail("nsidc-north", http.StatusBadGateway)
	e.web.set("hot-co2", "<html>maintenance</html>", `"x"`)
	res := e.sync(t)
	if len(res.stored) != len(defaultSources)-2 || strings.Join(res.failed, ",") != "hot-co2,nsidc-north" || !res.view {
		t.Fatalf("sync: %v", res)
	}
	for _, name := range []string{"hot-co2", "nsidc-north"} {
		if got := e.get(t, refKeyOf(name)); got.status != http.StatusNotFound {
			t.Errorf("%s stored", name)
		}
		if _, ok := e.state(t).Sources[name]; ok {
			t.Errorf("%s in the state", name)
		}
	}
	page := string(e.get(t, viewKey).body)
	if strings.Count(page, "not stored yet") != 2 || strings.Contains(page, "<h2>Acidity") || strings.Contains(page, "Arctic sea ice extent") {
		t.Error("page doesn't leave out the missing sources")
	}

	e.web.set("hot-co2", hotTxt(), `"p1"`)
	e.web.set("nsidc-north", nsidcCSV(10.11), `"n1"`)
	res = e.sync(t)
	if strings.Join(res.stored, ",") != "hot-co2,nsidc-north" || !res.view {
		t.Fatalf("retry: %v", res)
	}
	if h := e.web.requests("nsidc-north"); h[len(h)-1].Get("If-None-Match") != "" {
		t.Error("validators sent for a file that was never stored")
	}
	if page := string(e.get(t, viewKey).body); !strings.Contains(page, "<h2>Acidity") || strings.Contains(page, "not stored yet") {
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
	if len(res.stored) != 0 || !res.view {
		t.Fatalf("sync: %v", res)
	}
	if page := string(e.get(t, viewKey).body); !strings.Contains(page, "+0.84 °C") || !strings.Contains(page, "3\u202f794 m³/s") {
		t.Error("page not drawn from the copies in the bucket")
	}
}

func TestMissingCopyIsRefetched(t *testing.T) {
	e := newTestEnv(t)
	e.sync(t)
	e.del(t, refKeyOf("ohc-700"))
	e.del(t, viewKey)
	res := e.sync(t)
	if strings.Join(res.refetch, ",") != "ohc-700" || !res.view {
		t.Fatalf("sync: %v", res)
	}
	if _, ok := e.state(t).Sources["ohc-700"]; ok {
		t.Fatal("ohc-700 still in the state")
	}
	res = e.sync(t)
	if strings.Join(res.stored, ",") != "ohc-700" || !res.view {
		t.Fatalf("refetch: %v", res)
	}
	if got := e.get(t, refKeyOf("ohc-700")); got.status != http.StatusOK {
		t.Error("not stored again")
	}
}

func TestRacingSyncers(t *testing.T) {
	e := newTestEnv(t)
	e.sync(t)
	e.web.set("hadsst", hadsstCSV(0.91), `"h2"`)
	// Another syncer writes mut/sources while this one fetches.
	e.web.onFetch = func(hp string) {
		if hp == hostPath("hadsst") {
			e.s.s3.put(context.Background(), stateKey, "application/json", []byte(`{"sources":{}}`), "", "")
		}
	}
	_, err := e.s.sync(context.Background())
	if err == nil || !strings.Contains(err.Error(), "another sync") {
		t.Fatalf("err = %v", err)
	}
	if got := e.get(t, refKeyOf("hadsst")); !strings.Contains(string(got.body), "0.910000") {
		t.Error("file not stored before the state")
	}
}
