package main

import (
	"bytes"
	"compress/gzip"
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
// on, so earth-sync's requests are checked against what it enforces.
var featherdBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "earth-sync-test")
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
	testKeyID  = "earth-sync"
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

// set serves body for src, with a Last-Modified if it has an ETag.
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

// siblingFiles is what atmosphere and hydrosphere would have stored.
func siblingFiles() map[string]string {
	return map[string]string{
		"gistemp":          gistempCSV(1.19),
		"noaa-co2":         noaaCSV("deseasonalized", 315),
		"noaa-ch4":         noaaCSV("trend", 1640),
		"owid-co2":         owidCSV(),
		"noaa-gmsl":        lsaCSV(101),
		"psmsl-sydney":     psmslData(),
		"hadsst":           hadsstCSV(0.84),
		"ohc-700":          ohcDat(1955, 22.845),
		"ohc-2000":         ohcDat(2005, 32.533),
		"hot-co2":          hotTxt(),
		"nsidc-north":      nsidcCSV(10.11),
		"nsidc-south":      nsidcCSV(11.31),
		"usgs-mississippi": usgsRDB("00:45:12", 134000),
	}
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	endpoint := startFeatherd(t)
	web := &fakeWeb{files: map[string]*file{}, got: map[string][]http.Header{}}
	srv := httptest.NewServer(web)
	t.Cleanup(srv.Close)
	s, err := newSyncer(func(k string) string {
		return map[string]string{"FEATHERD": endpoint, "AWS_ACCESS_KEY_ID": testKeyID, "AWS_SECRET_ACCESS_KEY": testSecret,
			"HYDROSPHERE_BUCKET": "water"}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse(srv.URL)
	s.web = &http.Client{Transport: webTransport{base}}
	s.now = func() time.Time { return time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC) }
	s.log = log.New(io.Discard, "", 0)
	e := &testEnv{s: s, web: web}
	for _, b := range []string{"atmosphere", "water"} {
		if err := s.s3.in(b).createBucket(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range siblingFiles() {
		e.putSibling(t, name, body)
	}
	web.set("un-wpp", wppGz(8300000), `"0x8DD1BA9EBFD1565"`)
	return e
}

func sourceOf(name string) source {
	for _, s := range defaultSources {
		if s.Name == name {
			return s
		}
	}
	panic(name)
}

// putSibling stores body as atmosphere or hydrosphere would.
func (e *testEnv) putSibling(t *testing.T, name, body string) {
	t.Helper()
	src := sourceOf(name)
	if _, err := e.s.home(src).put(context.Background(), src.refKey(), "text/plain", []byte(body), "", ""); err != nil {
		t.Fatal(err)
	}
}

func (e *testEnv) delSibling(t *testing.T, name string) {
	t.Helper()
	src := sourceOf(name)
	resp, err := e.s.home(src).do(context.Background(), http.MethodDelete, src.refKey(), nil, nil, nil)
	if err != nil || resp.status != http.StatusNoContent {
		t.Fatalf("DELETE %s: %v %+v", src.refKey(), err, resp)
	}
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

func (e *testEnv) page(t *testing.T) string {
	t.Helper()
	resp := e.get(t, viewKey)
	if resp.status != http.StatusOK {
		t.Fatalf("%s: HTTP %d", viewKey, resp.status)
	}
	return string(resp.body)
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

// wppCSV is the UN's file in miniature: the world from 1950 to 2100, at
// pop2026 thousand people in 2026, rising 69 000 a year to a peak in 2084
// and falling 10 000 a year after, plus a 2101 with no 1 July figure; the
// six regions and the Americas; 160 small countries, a big one with a
// comma and markup in its name, and an area with no ISO code; and an
// income group, which is left out.
func wppCSV(pop2026 float64) string {
	var b strings.Builder
	b.WriteString("\ufeffSortOrder,LocID,Notes,ISO3_code,ISO2_code,LocTypeName,Location,Variant,Time,TPopulation1Jan,TPopulation1July,MedianAgePop,PopGrowthRate,Births,CBR,TFR,Deaths,CDR,LEx\n")
	row := func(id, iso, typ, name string, y int, pop, age, growth, births, cbr, tfr, deaths, cdr, lex float64) {
		if strings.Contains(name, ",") {
			name = `"` + name + `"`
		}
		fmt.Fprintf(&b, "1,%s,,%s,,%s,%s,Medium,%d,%.3f,%.3f,%.4f,%.3f,%.3f,%.3f,%.4f,%.3f,%.3f,%.4f\n",
			id, iso, typ, name, y, pop, pop, age, growth, births, cbr, tfr, deaths, cdr, lex)
	}
	pick := func(y int, v1950, v2026, v2100, other float64) float64 {
		switch y {
		case 1950:
			return v1950
		case 2026:
			return v2026
		case 2100:
			return v2100
		}
		return other
	}
	for y := 1950; y <= 2100; y++ {
		pop := pop2026 + float64(min(y, 2084)-2026)*69000 - float64(max(y-2084, 0))*10000
		row("900", "", "World", "World", y, pop, pick(y, 22.2, 31.1, 42.1, 30), 0.83, 132500, 16, pick(y, 4.85, 2.23, 1.84, 3), 63600, 7.7, pick(y, 46.4, 73.8, 81.7, 60))
		row("1503", "", "Income group", "High-income countries", y, 1, 40, 0, 1, 1, 1, 1, 1, 80)
		for i, id := range []string{"903", "935", "908", "904", "905", "909", "5505"} {
			row(id, "", "Geographic region", fmt.Sprintf("Region %s", id), y, float64(100000*(i+1)), 30, 1, 100, 10, 2, 50, 5, 70)
		}
		for i := range 160 {
			row(fmt.Sprint(1000+i), fmt.Sprintf("X%02X", i), "Country/Area", fmt.Sprintf("Country %d", i), y, float64(1000+i), 30, 1, 10, 10, 2, 5, 5, 70)
		}
		row("1", "BIG", "Country/Area", "Big <b>Land</b>, Rep.", y, 1500000, 39.4, -0.21, 9000, 6.1, 1.03, 11000, 7.9, 79.1)
		row("2", "", "Country/Area", "Nowhere", y, 9000000, 30, 1, 1, 1, 1, 1, 1, 1)
	}
	fmt.Fprintf(&b, "1,900,,,,World,World,Medium,2101,10000000,,,,,,,,,\n")
	return b.String()
}

func wppGz(pop2026 float64) string { return gz(wppCSV(pop2026)) }

func gz(s string) string {
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	io.WriteString(zw, s)
	zw.Close()
	return b.String()
}

func TestSyncReadsThenRevalidates(t *testing.T) {
	e := newTestEnv(t)
	res := e.sync(t)
	if strings.Join(res.stored, ",") != "un-wpp" || len(res.read) != len(defaultSources)-1 || !res.view || len(res.failed) != 0 {
		t.Fatalf("first sync: %v", res)
	}
	wpp := sourceOf("un-wpp")
	if k := wpp.refKey(); k != "refs/population.un.org/wpp/assets/Excel Files/1_Indicator (Standard)/CSV_FILES/WPP2024_Demographic_Indicators_Medium.csv.gz" {
		t.Errorf("WPP stored as %q", k)
	}
	if got := e.get(t, wpp.refKey()); got.status != http.StatusOK || string(got.body) != wppGz(8300000) {
		t.Errorf("WPP: HTTP %d, %d bytes; want the file as served", got.status, len(got.body))
	}
	// Nothing read from another bucket is stored in earth's.
	if got := e.get(t, sourceOf("hadsst").refKey()); got.status != http.StatusNotFound {
		t.Error("hydrosphere's file copied into earth's bucket")
	}
	st := e.state(t)
	files := siblingFiles()
	if g := st.Sources["hadsst"]; g.ETag != `"`+sha256Hex([]byte(files["hadsst"]))+`"` || g.SHA256 != sha256Hex([]byte(files["hadsst"])) || g.Stored.IsZero() {
		t.Errorf("hadsst state: %+v", g)
	}
	if g := st.Sources["un-wpp"]; g.ETag != `"0x8DD1BA9EBFD1565"` || g.LastModified == "" {
		t.Errorf("WPP state: %+v", g)
	}

	page := e.page(t)
	for _, want := range []string{
		// Air and water, as on their own pages.
		"Global temperature, 2025", "+1.19 °C", "CO₂ at Mauna Loa, Oct 2026", "Largest CO₂ emitters, 2025",
		"Global sea level, 1993 to 2024", "+101 mm", "Ocean heat, 0–2000 m, 2025", "+325 ZJ",
		"Arctic sea ice, 5 Dec 2026", "10.11 M km²", "The Mississippi at St. Louis, 5 Dec 2026", "3 794 m³/s",
		// People.
		"World population, 2026", "8.30 billion", "UN projection for 1 July; &#43;69.0 M a year; peaks at 12.30 billion in 2084",
		"Births, 2026", "132.5 M", "16.0 per 1,000 people; 63.6 M deaths, 7.7 per 1,000",
		"Children per woman, 2026", "2.23", "4.85 in 1950, 1.84 by 2100",
		"Life expectancy at birth, 2026", "73.8 years", "46.4 years in 1950, 81.7 years by 2100",
		"Median age, 2026", "31.1 years",
		"World, 2023: 8.09 billion; 2100: 12.14 billion",
		"Region 903, 2023: 0.10 billion", "Region 909", "2030, projected",
		"Most populous countries, 2026", "<td>Big &lt;b&gt;Land&lt;/b&gt;, Rep.</td><td>1500.0</td><td>−0.21</td>",
		"CO₂, 2025, t per person", "<td>12.2</td>",
		// Connections.
		"Seawater CO₂ per ppm in the air", "Ocean pH per 100 ppm of CO₂",
		"Sea surface warming per °C of global warming", "Arctic sea ice per °C of global warming",
		"CO₂ emitted per person, 2025",
		"<circle", "Best fit",
		"read from <span class=\"key-name\">water/refs/psmsl.org/data/obtaining/rlr.monthly.data/196.rlrdata</span>",
		"read from <span class=\"key-name\">atmosphere/refs/data.giss.nasa.gov/gistemp/tabledata_v4/GLB.Ts&#43;dSST.csv</span>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, bad := range []string{"NaN", "Region 5505", "High-income", "Nowhere", "<b>Land", "not stored yet", "bucket yet", "No data yet"} {
		if strings.Contains(page, bad) {
			t.Errorf("page has %q", bad)
		}
	}
	stateBefore := e.get(t, stateKey).etag

	res = e.sync(t)
	if len(res.unchanged) != len(defaultSources) || len(res.stored)+len(res.read) != 0 || res.view {
		t.Fatalf("second sync: %v", res)
	}
	if got := e.get(t, stateKey).etag; got != stateBefore {
		t.Error("an up-to-date run rewrote mut/sources")
	}
	h := e.web.requests("un-wpp")
	if len(h) != 2 || h[0].Get("If-None-Match") != "" || h[1].Get("If-None-Match") != `"0x8DD1BA9EBFD1565"` {
		t.Errorf("WPP requests: %v", h)
	}
}

func TestSiblingChangeRedrawsThePage(t *testing.T) {
	e := newTestEnv(t)
	e.sync(t)
	e.putSibling(t, "gistemp", gistempCSV(1.31))
	res := e.sync(t)
	if strings.Join(res.read, ",") != "gistemp" || len(res.stored) != 0 || !res.view {
		t.Fatalf("sync: %v", res)
	}
	if !strings.Contains(e.page(t), "+1.31 °C") {
		t.Error("page not redrawn with the new value")
	}
	// The same bytes stored again: featherd's ETag is the same, so a 304.
	e.putSibling(t, "gistemp", gistempCSV(1.31))
	if res := e.sync(t); len(res.unchanged) != len(defaultSources) || res.view {
		t.Fatalf("same bytes: %v", res)
	}

	e.web.set("un-wpp", wppGz(8400000), `"0x2"`)
	res = e.sync(t)
	if strings.Join(res.stored, ",") != "un-wpp" || !res.view {
		t.Fatalf("new WPP: %v", res)
	}
	if !strings.Contains(e.page(t), "8.40 billion") {
		t.Error("page not redrawn with the UN's new file")
	}
}

func TestMissingSiblingFilesAreLeftOut(t *testing.T) {
	e := newTestEnv(t)
	e.delSibling(t, "hot-co2")
	e.delSibling(t, "owid-co2")
	res := e.sync(t)
	if strings.Join(res.failed, ",") != "owid-co2,hot-co2" || !res.view {
		t.Fatalf("sync: %v", res)
	}
	page := e.page(t)
	if strings.Count(page, "not in the atmosphere bucket yet") != 1 || strings.Count(page, "not in the water bucket yet") != 1 {
		t.Error("page doesn't say which files are missing")
	}
	for _, bad := range []string{"<h3>Acidity", "Largest CO₂ emitters", "CO₂ emitted per person", "Ocean pH per 100 ppm", "CO₂, 2025, t per person"} {
		if strings.Contains(page, bad) {
			t.Errorf("page has %q without its files", bad)
		}
	}
	if !strings.Contains(page, "Arctic sea ice per °C") {
		t.Error("a connection with both its files left out")
	}

	e.putSibling(t, "hot-co2", hotTxt())
	e.putSibling(t, "owid-co2", owidCSV())
	res = e.sync(t)
	if strings.Join(res.read, ",") != "owid-co2,hot-co2" || !res.view {
		t.Fatalf("retry: %v", res)
	}
	if page := e.page(t); !strings.Contains(page, "<h3>Acidity") || strings.Contains(page, "bucket yet") {
		t.Error("page not complete once the files are there")
	}
}

func TestSiblingCopyRemovedLater(t *testing.T) {
	e := newTestEnv(t)
	e.sync(t)
	e.delSibling(t, "ohc-700")
	e.putSibling(t, "hadsst", hadsstCSV(0.91)) // so the page is redrawn
	res := e.sync(t)
	if strings.Join(res.failed, ",") != "ohc-700" || strings.Join(res.read, ",") != "hadsst" || !res.view {
		t.Fatalf("sync: %v", res)
	}
	// earth keeps no copy of its own, so the heat chart has only the
	// 0–2000 m line, and the state is cleared so the file is read in full
	// once it's back.
	if page := e.page(t); strings.Contains(page, "0–700 m, 2025") {
		t.Error("page draws a file that's gone")
	}
	if strings.Join(res.refetch, ",") != "ohc-700" {
		t.Errorf("refetch: %v", res.refetch)
	}
	if _, ok := e.state(t).Sources["ohc-700"]; ok {
		t.Error("ohc-700 still in the state")
	}
	e.putSibling(t, "ohc-700", ohcDat(1955, 22.845))
	if res := e.sync(t); strings.Join(res.read, ",") != "ohc-700" || !res.view {
		t.Fatalf("back: %v", res)
	}
}

func TestBrokenSiblingFileIsLeftOut(t *testing.T) {
	e := newTestEnv(t)
	e.putSibling(t, "nsidc-north", "<html>oops</html>")
	e.web.set("un-wpp", "<html>maintenance</html>", `"x"`)
	res := e.sync(t)
	if strings.Join(res.failed, ",") != "nsidc-north,un-wpp" || !res.view {
		t.Fatalf("sync: %v", res)
	}
	if got := e.get(t, sourceOf("un-wpp").refKey()); got.status != http.StatusNotFound {
		t.Error("a broken UN file stored")
	}
	if page := e.page(t); strings.Contains(page, "Arctic sea ice extent") || strings.Contains(page, "World population") {
		t.Error("page draws a broken file")
	}
}

func TestEverySourceFailing(t *testing.T) {
	e := newTestEnv(t)
	for name := range siblingFiles() {
		e.delSibling(t, name)
	}
	e.web.fail("un-wpp", http.StatusServiceUnavailable)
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
	if len(res.stored)+len(res.read) != 0 || !res.view {
		t.Fatalf("sync: %v", res)
	}
	if page := e.page(t); !strings.Contains(page, "8.30 billion") || !strings.Contains(page, "+0.84 °C") {
		t.Error("page not drawn from the copies in the buckets")
	}
}

func TestRacingSyncers(t *testing.T) {
	e := newTestEnv(t)
	e.sync(t)
	e.web.set("un-wpp", wppGz(8400000), `"0x2"`)
	e.web.onFetch = func(hp string) {
		if hp == hostPath("un-wpp") {
			e.s.s3.put(context.Background(), stateKey, "application/json", []byte(`{"sources":{}}`), "", "")
		}
	}
	_, err := e.s.sync(context.Background())
	if err == nil || !strings.Contains(err.Error(), "another sync") {
		t.Fatalf("err = %v", err)
	}
	if got := e.get(t, sourceOf("un-wpp").refKey()); string(got.body) != wppGz(8400000) {
		t.Error("file not stored before the state")
	}
}
