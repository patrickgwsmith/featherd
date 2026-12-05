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

// maxBody is featherd's default --max-object-bytes. OWID's file, the
// largest, is about 15 MB.
const maxBody = 20 << 20

// A source is one file mirrored from its publisher. parse checks the body
// and puts what the page needs into d; a body it rejects isn't stored.
type source struct {
	Name      string // its key in mut/sources
	Title     string
	Publisher string
	URL       string // the file
	Page      string // the dataset's page, for people
	parse     func(body []byte, d *datasets) error
}

var defaultSources = []source{
	{
		Name: "gistemp", Title: "GISTEMP v4, global land-ocean temperature index", Publisher: "NASA GISS",
		URL:   "https://data.giss.nasa.gov/gistemp/tabledata_v4/GLB.Ts+dSST.csv",
		Page:  "https://data.giss.nasa.gov/gistemp/",
		parse: func(b []byte, d *datasets) (err error) { d.Temp, err = parseGISTEMP(b); return },
	},
	{
		Name: "noaa-co2", Title: "Monthly mean CO₂ at Mauna Loa", Publisher: "NOAA GML",
		URL:   "https://gml.noaa.gov/webdata/ccgg/trends/co2/co2_mm_mlo.csv",
		Page:  "https://gml.noaa.gov/ccgg/trends/",
		parse: func(b []byte, d *datasets) (err error) { d.CO2, err = parseNOAA(b, "deseasonalized"); return },
	},
	{
		Name: "noaa-ch4", Title: "Monthly global mean CH₄", Publisher: "NOAA GML",
		URL:   "https://gml.noaa.gov/webdata/ccgg/trends/ch4/ch4_mm_gl.csv",
		Page:  "https://gml.noaa.gov/ccgg/trends_ch4/",
		parse: func(b []byte, d *datasets) (err error) { d.CH4, err = parseNOAA(b, "trend"); return },
	},
	{
		Name: "owid-co2", Title: "CO₂ and greenhouse gas emissions", Publisher: "Our World in Data",
		URL:   "https://raw.githubusercontent.com/owid/co2-data/master/owid-co2-data.csv",
		Page:  "https://github.com/owid/co2-data",
		parse: func(b []byte, d *datasets) (err error) { d.OWID, err = parseOWID(b); return },
	},
}

// refKey is where a source's file is mirrored: refs/<host><path>. Keys
// come only from the fixed source URLs.
func (src source) refKey() string {
	u, err := url.Parse(src.URL)
	if err != nil {
		panic(err)
	}
	return "refs/" + u.Host + u.Path
}

// sourceState is what mut/sources keeps per source: the validators for
// the next conditional GET, and the sha256 of the copy in the bucket.
type sourceState struct {
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"last_modified,omitempty"`
	SHA256       string    `json:"sha256,omitempty"`
	Size         int       `json:"size,omitempty"`
	Stored       time.Time `json:"stored,omitzero"` // when this copy was stored
}

type state struct {
	Sources map[string]sourceState `json:"sources"`
}

type syncer struct {
	s3      *s3Client
	web     *http.Client
	sources []source
	now     func() time.Time
	log     *log.Logger
}

// fetched is one source's conditional GET.
type fetched struct {
	notModified        bool
	body               []byte
	data               datasets // parsed from body
	etag, lastModified string
	err                error
}

type result struct {
	stored, same, unchanged []string
	failed                  []string
	refetch                 []string // missing from the bucket, so cleared
	view                    bool
}

func (r result) String() string {
	var parts []string
	add := func(what string, names []string) {
		if len(names) > 0 {
			parts = append(parts, fmt.Sprintf("%d %s (%s)", len(names), what, strings.Join(names, ", ")))
		}
	}
	add("stored", r.stored)
	add("unchanged", append(append([]string{}, r.unchanged...), r.same...))
	add("failed", r.failed)
	add("missing from the bucket, refetched next run", r.refetch)
	s := "synced: " + strings.Join(parts, ", ")
	if r.view {
		s += "; wrote " + viewKey
	}
	return s
}

// sync runs once: fetch every source, store the changed ones, redraw the
// page if anything changed or it's missing, and then move mut/sources.
// Files are stored before the page, and the page before the state, so a
// failure anywhere leaves the state behind and the next run repeats it.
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
			if st.SHA256 == prev.SHA256 {
				// Served in full but the same bytes, as when a server
				// changes its validators without changing the file.
				res.same = append(res.same, src.Name)
			} else {
				if _, err := s.s3.put(ctx, src.refKey(), "text/csv; charset=utf-8", f.body, "", ""); err != nil {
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
		// A copy that's gone from the bucket, or no longer parses, is
		// fetched in full next run.
		for _, name := range missing {
			if _, ok := next.Sources[name]; ok {
				delete(next.Sources, name)
				res.refetch = append(res.refetch, name)
			}
		}
		page, err := renderPage(d, s.sources, next, now)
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

// fetch GETs src with its validators. A 200's body must parse before it's
// returned, so a broken file or an error page is never stored.
func (s *syncer) fetch(ctx context.Context, src source, prev sourceState) fetched {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.URL, nil)
	if err != nil {
		return fetched{err: err}
	}
	req.Header.Set("User-Agent", "atmosphere-sync (featherd example)")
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
	if err := src.parse(body, &f.data); err != nil {
		return fetched{err: fmt.Errorf("%s doesn't parse, not stored: %v", src.URL, err)}
	}
	return f
}

// load gathers every source's data for the page: from this run's fetch
// where it returned a body, else from the copy in the bucket. It returns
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
		resp, err := s.s3.get(ctx, src.refKey())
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
