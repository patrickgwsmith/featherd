package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	stateKey = "mut/sources"
	viewKey  = "view/index.html"
)

// maxBody is featherd's default --max-object-bytes. The UN's file, the
// only one earth mirrors itself, is about 16.5 MB.
const maxBody = 20 << 20

// A source is one file the page draws. Most are read from the bucket of
// the example that mirrors them, atmosphere or hydrosphere, so each file
// is fetched from its publisher once and kept once; the rest are fetched
// from their publishers and mirrored into earth's own bucket. parse
// checks the body and puts what the page needs into d; a body it rejects
// isn't stored or drawn.
type source struct {
	Name      string // its key in mut/sources, and in its example's
	Title     string
	Publisher string
	URL       string // the publisher's file
	Page      string // the dataset's page, for people
	Ref       string // its key, for a URL with a query; else refs/<host><path>
	Type      string // its Content-Type, for a file earth stores
	// Example, if set, is the example whose bucket has the file at
	// refKey(): "atmosphere" or "hydrosphere". earth reads it from there
	// and never stores it.
	Example string
	parse   func(body []byte, d *datasets) error
}

const usgsSite = "07010000" // Mississippi River at St. Louis, MO, as in hydrosphere

var defaultSources = []source{
	// atmosphere's, as in examples/atmosphere/sync.go.
	{
		Name: "gistemp", Title: "GISTEMP v4, global land-ocean temperature index", Publisher: "NASA GISS", Example: "atmosphere",
		URL:   "https://data.giss.nasa.gov/gistemp/tabledata_v4/GLB.Ts+dSST.csv",
		Page:  "https://data.giss.nasa.gov/gistemp/",
		parse: func(b []byte, d *datasets) (err error) { d.Temp, err = parseGISTEMP(b); return },
	},
	{
		Name: "noaa-co2", Title: "Monthly mean CO₂ at Mauna Loa", Publisher: "NOAA GML", Example: "atmosphere",
		URL:   "https://gml.noaa.gov/webdata/ccgg/trends/co2/co2_mm_mlo.csv",
		Page:  "https://gml.noaa.gov/ccgg/trends/",
		parse: func(b []byte, d *datasets) (err error) { d.CO2, err = parseNOAA(b, "deseasonalized"); return },
	},
	{
		Name: "noaa-ch4", Title: "Monthly global mean CH₄", Publisher: "NOAA GML", Example: "atmosphere",
		URL:   "https://gml.noaa.gov/webdata/ccgg/trends/ch4/ch4_mm_gl.csv",
		Page:  "https://gml.noaa.gov/ccgg/trends_ch4/",
		parse: func(b []byte, d *datasets) (err error) { d.CH4, err = parseNOAA(b, "trend"); return },
	},
	{
		Name: "owid-co2", Title: "CO₂ and greenhouse gas emissions", Publisher: "Our World in Data", Example: "atmosphere",
		URL:   "https://raw.githubusercontent.com/owid/co2-data/master/owid-co2-data.csv",
		Page:  "https://github.com/owid/co2-data",
		parse: func(b []byte, d *datasets) (err error) { d.OWID, err = parseOWID(b); return },
	},
	// hydrosphere's, as in examples/hydrosphere/sync.go.
	{
		Name: "noaa-gmsl", Title: "Global mean sea level from satellite altimetry", Publisher: "NOAA Laboratory for Satellite Altimetry", Example: "hydrosphere",
		URL:   "https://www.star.nesdis.noaa.gov/socd/lsa/SeaLevelRise/slr/slr_sla_gbl_free_ref_90.csv",
		Page:  "https://www.star.nesdis.noaa.gov/socd/lsa/SeaLevelRise/",
		parse: func(b []byte, d *datasets) (err error) { d.GMSL, err = parseLSA(b); return },
	},
	{
		Name: "psmsl-sydney", Title: "Monthly mean sea level, Fort Denison 2, Sydney (station 196)", Publisher: "Permanent Service for Mean Sea Level", Example: "hydrosphere",
		URL:   "https://psmsl.org/data/obtaining/rlr.monthly.data/196.rlrdata",
		Page:  "https://psmsl.org/data/obtaining/stations/196.php",
		parse: func(b []byte, d *datasets) (err error) { d.Tide, err = parsePSMSL(b); return },
	},
	{
		Name: "hadsst", Title: "HadSST4 global sea surface temperature", Publisher: "Met Office Hadley Centre", Example: "hydrosphere",
		URL:   "https://www.metoffice.gov.uk/hadobs/hadsst4/data/data/HadSST.4.2.0.0_monthly_GLOBE.csv",
		Page:  "https://www.metoffice.gov.uk/hadobs/hadsst4/",
		parse: func(b []byte, d *datasets) (err error) { d.SST, err = parseHadSST(b); return },
	},
	{
		Name: "ohc-700", Title: "Ocean heat content, 0–700 m, yearly", Publisher: "NOAA NCEI", Example: "hydrosphere",
		URL:   "https://www.ncei.noaa.gov/data/oceans/woa/DATA_ANALYSIS/3M_HEAT_CONTENT/DATA/basin/yearly/h22-w0-700m.dat",
		Page:  "https://www.ncei.noaa.gov/access/global-ocean-heat-content/",
		parse: func(b []byte, d *datasets) (err error) { d.OHC700, err = parseOHC(b, 50); return },
	},
	{
		Name: "ohc-2000", Title: "Ocean heat content, 0–2000 m, yearly", Publisher: "NOAA NCEI", Example: "hydrosphere",
		URL:   "https://www.ncei.noaa.gov/data/oceans/woa/DATA_ANALYSIS/3M_HEAT_CONTENT/DATA/basin/yearly/h22-w0-2000m.dat",
		Page:  "https://www.ncei.noaa.gov/access/global-ocean-heat-content/",
		parse: func(b []byte, d *datasets) (err error) { d.OHC2000, err = parseOHC(b, 15); return },
	},
	{
		Name: "hot-co2", Title: "HOT surface CO₂ system data, Station ALOHA", Publisher: "Hawaii Ocean Time-series, University of Hawaiʻi", Example: "hydrosphere",
		URL:   "https://hahana.soest.hawaii.edu/hot/hotco2/HOT_surface_CO2.txt",
		Page:  "https://hahana.soest.hawaii.edu/hot/hotco2/hotco2.html",
		parse: func(b []byte, d *datasets) (err error) { d.PH, err = parseHOT(b); return },
	},
	{
		Name: "nsidc-north", Title: "Sea Ice Index v4, Arctic daily extent", Publisher: "NSIDC", Example: "hydrosphere",
		URL:   "https://noaadata.apps.nsidc.org/NOAA/G02135/north/daily/data/N_seaice_extent_daily_v4.0.csv",
		Page:  "https://nsidc.org/data/g02135",
		parse: func(b []byte, d *datasets) (err error) { d.IceN, err = parseNSIDC(b); return },
	},
	{
		Name: "nsidc-south", Title: "Sea Ice Index v4, Antarctic daily extent", Publisher: "NSIDC", Example: "hydrosphere",
		URL:   "https://noaadata.apps.nsidc.org/NOAA/G02135/south/daily/data/S_seaice_extent_daily_v4.0.csv",
		Page:  "https://nsidc.org/data/g02135",
		parse: func(b []byte, d *datasets) (err error) { d.IceS, err = parseNSIDC(b); return },
	},
	{
		Name: "usgs-mississippi", Title: "Daily mean discharge, Mississippi River at St. Louis (" + usgsSite + ")", Publisher: "USGS", Example: "hydrosphere",
		URL:   "https://waterservices.usgs.gov/nwis/dv/?format=rdb&sites=" + usgsSite + "&parameterCd=00060&statCd=00003&startDT=1861-01-01",
		Page:  "https://waterdata.usgs.gov/monitoring-location/" + usgsSite + "/",
		Ref:   "refs/waterservices.usgs.gov/nwis/dv/" + usgsSite + "-00060-00003.rdb",
		parse: func(b []byte, d *datasets) (err error) { d.River, err = parseUSGS(b); return },
	},
	// earth's own.
	{
		Name: "un-wpp", Title: "World Population Prospects 2024, demographic indicators, medium variant", Publisher: "United Nations Population Division",
		URL:   "https://population.un.org/wpp/assets/Excel%20Files/1_Indicator%20(Standard)/CSV_FILES/WPP2024_Demographic_Indicators_Medium.csv.gz",
		Page:  "https://population.un.org/wpp/",
		Type:  "application/gzip",
		parse: func(b []byte, d *datasets) (err error) { d.Pop, err = parseWPP(b); return },
	},
}

// refKey is where a source's file is kept: refs/<host><path>, or Ref for
// a URL whose query picks the data, in earth's bucket or its example's.
// Keys come only from the fixed source list.
func (src source) refKey() string {
	if src.Ref != "" {
		return src.Ref
	}
	u, err := url.Parse(src.URL)
	if err != nil {
		panic(err)
	}
	return "refs/" + u.Host + u.Path
}

// sourceState is what mut/sources keeps per source: the validators for
// the next conditional GET, and the sha256 of the copy drawn. For a file
// read from another example's bucket, the ETag is featherd's, the sha256
// in quotes, and Stored is when earth first saw that copy.
type sourceState struct {
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"last_modified,omitempty"`
	SHA256       string    `json:"sha256,omitempty"`
	Size         int       `json:"size,omitempty"`
	Stored       time.Time `json:"stored,omitzero"`
}

type state struct {
	Sources map[string]sourceState `json:"sources"`
}

type syncer struct {
	s3      *s3Client
	web     *http.Client
	sources []source
	buckets map[string]string // example → its bucket
	now     func() time.Time
	log     *log.Logger
}

// fetched is one source's conditional GET.
type fetched struct {
	notModified        bool
	body               []byte
	etag, lastModified string
	err                error
}

type result struct {
	stored    []string // fetched from a publisher and stored in earth's bucket
	read      []string // a new copy read from atmosphere's or hydrosphere's bucket
	same      []string // served in full, but the bytes drawn already
	unchanged []string // 304
	failed    []string
	refetch   []string // missing, so cleared
	view      bool
}

func (r result) String() string {
	var parts []string
	add := func(what string, names []string) {
		if len(names) > 0 {
			parts = append(parts, fmt.Sprintf("%d %s (%s)", len(names), what, strings.Join(names, ", ")))
		}
	}
	add("stored", r.stored)
	add("read", r.read)
	add("unchanged", append(append([]string{}, r.unchanged...), r.same...))
	add("failed", r.failed)
	add("missing, fetched in full next run", r.refetch)
	s := "synced: " + strings.Join(parts, ", ")
	if r.view {
		s += "; wrote " + viewKey
	}
	return s
}

// sync runs once: fetch every source, store the changed ones earth
// mirrors, redraw the page if anything changed or it's missing, and then
// move mut/sources. Files are stored before the page, and the page before
// the state, so a failure anywhere leaves the state behind and the next
// run repeats it.
func (s *syncer) sync(ctx context.Context) (result, error) {
	var res result
	if err := s.s3.createBucket(ctx); err != nil {
		return res, err
	}
	old, stateETag, err := s.loadState(ctx)
	if err != nil {
		return res, err
	}
	next := state{Sources: map[string]sourceState{}}
	for k, v := range old.Sources {
		next.Sources[k] = v
	}

	got := make([]fetched, len(s.sources))
	var wg sync.WaitGroup
	for i, src := range s.sources {
		wg.Go(func() { got[i] = s.fetch(ctx, src, old.Sources[src.Name]) })
	}
	wg.Wait()

	now := s.now().UTC()
	changed := false
	for i, src := range s.sources {
		f, prev := got[i], old.Sources[src.Name]
		switch {
		case f.err != nil:
			s.log.Printf("%s: %v", src.Name, f.err)
			res.failed = append(res.failed, src.Name)
		case f.notModified:
			res.unchanged = append(res.unchanged, src.Name)
		default:
			st := sourceState{ETag: f.etag, LastModified: f.lastModified, SHA256: sha256Hex(f.body), Size: len(f.body), Stored: prev.Stored}
			switch {
			case st.SHA256 == prev.SHA256:
				// Served in full but the same bytes, as when a server
				// changes its validators without changing the file.
				res.same = append(res.same, src.Name)
			case src.Example != "":
				st.Stored = now
				res.read = append(res.read, src.Name)
				changed = true
			default:
				if _, err := s.s3.put(ctx, src.refKey(), src.Type, f.body, "", ""); err != nil {
					return res, err
				}
				st.Stored = now
				res.stored = append(res.stored, src.Name)
				changed = true
			}
			next.Sources[src.Name] = st
		}
	}
	if len(res.failed) == len(s.sources) {
		return res, fmt.Errorf("every source failed: %s", strings.Join(res.failed, ", "))
	}

	write := changed
	if !write {
		resp, err := s.s3.head(ctx, viewKey)
		if err != nil {
			return res, err
		}
		write = resp.status == http.StatusNotFound
	}
	if write {
		d, missing, err := s.load(ctx, got)
		if err != nil {
			return res, err
		}
		// A copy that's gone, or no longer parses, is fetched in full
		// next run.
		for _, name := range missing {
			if _, ok := next.Sources[name]; ok {
				delete(next.Sources, name)
				res.refetch = append(res.refetch, name)
			}
		}
		page, err := renderPage(d, s.sources, s.buckets, next, now)
		if err != nil {
			return res, err
		}
		if _, err := s.s3.put(ctx, viewKey, "text/html; charset=utf-8", page, "", ""); err != nil {
			return res, err
		}
		res.view = true
	}

	if !sameState(old, next) {
		body, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			return res, err
		}
		cond, val := "If-Match", stateETag
		if stateETag == "" {
			cond, val = "If-None-Match", "*"
		}
		resp, err := s.s3.put(ctx, stateKey, "application/json", append(body, '\n'), cond, val)
		if err != nil {
			return res, err
		}
		if resp.status == http.StatusPreconditionFailed {
			return res, errors.New("another sync wrote " + stateKey + " first; the files are stored, and the next run will catch up")
		}
	}
	return res, nil
}

func (s *syncer) loadState(ctx context.Context) (state, string, error) {
	var st state
	resp, err := s.s3.get(ctx, stateKey)
	if err != nil {
		return st, "", err
	}
	if resp.status == http.StatusNotFound {
		return st, "", nil
	}
	if err := json.Unmarshal(resp.body, &st); err != nil {
		return st, "", fmt.Errorf("%s: %v", stateKey, err)
	}
	return st, resp.etag, nil
}

func sameState(a, b state) bool {
	if len(a.Sources) != len(b.Sources) {
		return false
	}
	for k, v := range a.Sources {
		if w, ok := b.Sources[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// home is the client for the bucket a source is kept in.
func (s *syncer) home(src source) *s3Client {
	if src.Example == "" {
		return s.s3
	}
	return s.s3.in(s.buckets[src.Example])
}

// fetch GETs src with its validators, from its publisher or from its
// example's bucket. A 200's body must parse before it's returned, so a
// broken file or an error page is never stored or drawn.
func (s *syncer) fetch(ctx context.Context, src source, prev sourceState) fetched {
	if src.Example != "" {
		return s.fetchCopy(ctx, src, prev)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.URL, nil)
	if err != nil {
		return fetched{err: err}
	}
	req.Header.Set("User-Agent", "earth-sync (featherd example)")
	// Only send validators for a copy that's in the bucket.
	if prev.SHA256 != "" {
		if prev.ETag != "" {
			req.Header.Set("If-None-Match", prev.ETag)
		}
		if prev.LastModified != "" {
			req.Header.Set("If-Modified-Since", prev.LastModified)
		}
	}
	resp, err := s.web.Do(req)
	if err != nil {
		return fetched{err: err}
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotModified:
		if prev.SHA256 != "" {
			return fetched{notModified: true}
		}
		return fetched{err: errors.New("HTTP 304 to an unconditional GET")}
	default:
		return fetched{err: fmt.Errorf("GET %s: HTTP %d", src.URL, resp.StatusCode)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return fetched{err: fmt.Errorf("GET %s: %v", src.URL, err)}
	}
	if len(body) > maxBody {
		return fetched{err: fmt.Errorf("GET %s: larger than %d bytes", src.URL, maxBody)}
	}
	f := fetched{body: body, etag: resp.Header.Get("ETag"), lastModified: resp.Header.Get("Last-Modified")}
	if err := src.parse(body, &datasets{}); err != nil {
		return fetched{err: fmt.Errorf("%s doesn't parse, not stored: %v", src.URL, err)}
	}
	return f
}

// fetchCopy GETs src from its example's bucket, with featherd's ETag for
// the copy drawn last, so an unchanged copy is a 304.
func (s *syncer) fetchCopy(ctx context.Context, src source, prev sourceState) fetched {
	bucket, key := s.buckets[src.Example], src.refKey()
	etag := ""
	if prev.SHA256 != "" {
		etag = prev.ETag
	}
	resp, err := s.home(src).getIf(ctx, key, etag)
	if err != nil {
		return fetched{err: err}
	}
	switch resp.status {
	case http.StatusNotModified:
		if etag != "" {
			return fetched{notModified: true}
		}
		return fetched{err: errors.New("HTTP 304 to an unconditional GET")}
	case http.StatusNotFound:
		return fetched{err: fmt.Errorf("%s/%s: not there; is %s deployed?", bucket, key, src.Example)}
	}
	if err := src.parse(bytes.Clone(resp.body), &datasets{}); err != nil {
		return fetched{err: fmt.Errorf("%s/%s doesn't parse: %v", bucket, key, err)}
	}
	return fetched{body: resp.body, etag: resp.etag}
}

// load gathers every source's data for the page: from this run's fetch
// where it returned a body, else from the copy in its bucket. It returns
// the sources whose copy is missing or doesn't parse; the page leaves
// them out.
func (s *syncer) load(ctx context.Context, got []fetched) (*datasets, []string, error) {
	d := &datasets{}
	var missing []string
	for i, src := range s.sources {
		if got[i].body != nil {
			if err := src.parse(got[i].body, d); err != nil {
				return nil, nil, err // parsed once already
			}
			continue
		}
		resp, err := s.home(src).get(ctx, src.refKey())
		if err != nil {
			return nil, nil, err
		}
		if resp.status == http.StatusNotFound {
			missing = append(missing, src.Name)
			continue
		}
		if err := src.parse(bytes.Clone(resp.body), d); err != nil {
			s.log.Printf("%s: the copy in the bucket doesn't parse: %v", src.Name, err)
			missing = append(missing, src.Name)
		}
	}
	return d, missing, nil
}
