package main

import (
	"bytes"
	"html/template"
	"time"
)

// The page has a part per sphere, air, water and people, and one for
// where they meet. Each part has its headline numbers, its charts in
// groups and any tables.

type group struct {
	Title  string
	Charts []chart
}

// table is a ranking: a number, a name, then figures.
type table struct {
	Title, Note string
	Head        []string
	Rows        [][]string
}

type part struct {
	ID, Title, Lede string
	Stats           []stat
	Groups          []group
	Tables          []table
}

// add appends charts to the group titled title, starting one if the last
// group has another title.
func (p *part) add(title string, c ...chart) {
	if len(c) == 0 {
		return
	}
	if n := len(p.Groups); n > 0 && p.Groups[n-1].Title == title {
		p.Groups[n-1].Charts = append(p.Groups[n-1].Charts, c...)
		return
	}
	p.Groups = append(p.Groups, group{title, c})
}

type sourceInfo struct {
	source
	Key, Bucket  string // Bucket is the other example's, for a file read from there
	LastModified string
	Stored       time.Time
	Missing      bool
}

type pageData struct {
	Parts     []part
	Sources   []sourceInfo
	Generated time.Time
}

// renderPage draws view/index.html from whichever sources have a copy.
// now picks the year of the population figures, which past the UN's
// estimates are its projections.
func renderPage(d *datasets, sources []source, buckets map[string]string, st state, now time.Time) ([]byte, error) {
	p := pageData{Generated: now}
	p.Parts = []part{airPart(d), waterPart(d), peoplePart(d, now.Year()), linksPart(d)}
	for _, src := range sources {
		s := st.Sources[src.Name]
		p.Sources = append(p.Sources, sourceInfo{source: src, Key: src.refKey(), Bucket: buckets[src.Example],
			LastModified: s.LastModified, Stored: s.Stored, Missing: s.SHA256 == ""})
	}
	var b bytes.Buffer
	if err := pageTmpl.Execute(&b, p); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

var pageTmpl = template.Must(template.New("page").Funcs(template.FuncMap{
	"date": func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format("2 Jan 2006, 15:04 UTC")
	},
	"iso": func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
}).Parse(`<!doctype html>
<html lang="en">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Earth</title>
<style>
body { font: 16px/1.5 system-ui, sans-serif; max-width: 52rem; margin: 2rem auto; padding: 0 1rem; color: #222; }
a { color: #0645ad; text-decoration: none; }
h1 { margin-bottom: 0.25rem; }
h2 { font-size: 1.4rem; margin: 3rem 0 0.25rem; padding-top: 1rem; border-top: 1px solid #ddd; }
h3 { font-size: 1.05rem; margin: 2rem 0 0.5rem; }
nav { display: flex; gap: 1rem; font-size: 0.95rem; }
.lede, .meta, footer { color: #666; }
.meta { font-size: 0.85rem; }
.stats { display: grid; grid-template-columns: repeat(auto-fill, minmax(15rem, 1fr)); gap: 0.75rem; margin: 1.25rem 0; }
.stats div { border: 1px solid #ddd; border-radius: 0.4rem; padding: 0.6rem 0.8rem; }
.stats dt { color: #666; font-size: 0.85rem; }
.stats dd { margin: 0; font-size: 1.5rem; font-variant-numeric: tabular-nums; }
.stats .note { font-size: 0.8rem; color: #666; }
.chart { margin: 1.5rem 0; }
.chart figcaption { color: #666; font-size: 0.85rem; }
.chart figcaption strong { color: #222; font-size: 1rem; display: block; }
.chart svg { display: block; width: 100%; height: auto; }
.chart polyline { fill: none; stroke: var(--c); stroke-width: 2; stroke-linejoin: round; }
.chart polyline.thin { stroke-width: 0.75; opacity: 0.4; }
.chart polyline.proj { stroke-dasharray: 5 4; }
.chart circle { fill: var(--c); opacity: 0.75; }
.chart .grid { stroke: #e5e7eb; }
.chart .zero { stroke: #9ca3af; }
.chart .axis { fill: #888; font-size: 11px; }
.chart .hover { fill: transparent; }
.chart .hover:hover { fill: rgba(127, 127, 127, 0.15); }
.legend { list-style: none; margin: 0.25rem 0 0; padding: 0; display: flex; flex-wrap: wrap; gap: 0.25rem 1rem; font-size: 0.85rem; }
.legend li { color: var(--c); }
.legend .key { display: inline-block; width: 0.9em; height: 0.2em; margin-right: 0.35em; vertical-align: middle; background: currentColor; }
.legend .key.dot { width: 0.5em; height: 0.5em; border-radius: 50%; }
.s-temp { --c: #dc2626; } .s-co2 { --c: #2563eb; } .s-ch4 { --c: #d97706; }
.s-sea { --c: #2563eb; } .s-tide { --c: #0d9488; } .s-sst { --c: #0891b2; }
.s-ohc { --c: #ea580c; } .s-ohc2 { --c: #9f1239; } .s-ph { --c: #7c3aed; }
.s-arctic { --c: #0284c7; } .s-antarctic { --c: #4f46e5; } .s-river { --c: #4d7c0f; }
.s-world { --c: #222; } .s-births { --c: #16a34a; } .s-deaths { --c: #6b7280; } .s-lex { --c: #db2777; } .s-age { --c: #0d9488; }
.s-r0 { --c: #d97706; } .s-r1 { --c: #dc2626; } .s-r2 { --c: #2563eb; } .s-r3 { --c: #16a34a; } .s-r4 { --c: #7c3aed; } .s-r5 { --c: #0891b2; }
.s-ref { --c: #9ca3af; } .s-fit { --c: #9ca3af; } .s-percap { --c: #2563eb; }
table { border-collapse: collapse; width: 100%; font-size: 0.9rem; font-variant-numeric: tabular-nums; }
th, td { padding: 0.3rem 0.5rem; border-bottom: 1px solid #ddd; text-align: right; }
th:nth-child(2), td:nth-child(2) { text-align: left; }
th { font-weight: 600; vertical-align: bottom; }
.sources li { margin-bottom: 0.4rem; }
.key-name { font-family: ui-monospace, monospace; font-size: 0.8rem; }
footer { font-size: 0.8rem; margin-top: 2rem; }
@media (prefers-color-scheme: dark) {
  body { background: #111; color: #ddd; } a { color: #8ab4f8; } .chart figcaption strong { color: #ddd; }
  h2, .stats div, th, td { border-color: #333; } .chart .grid { stroke: #333; }
  .s-temp { --c: #f87171; } .s-co2 { --c: #60a5fa; } .s-ch4 { --c: #fbbf24; }
  .s-sea { --c: #60a5fa; } .s-tide { --c: #2dd4bf; } .s-sst { --c: #22d3ee; }
  .s-ohc { --c: #fb923c; } .s-ohc2 { --c: #fb7185; } .s-ph { --c: #a78bfa; }
  .s-arctic { --c: #38bdf8; } .s-antarctic { --c: #818cf8; } .s-river { --c: #a3e635; }
  .s-world { --c: #eee; } .s-births { --c: #4ade80; } .s-deaths { --c: #9ca3af; } .s-lex { --c: #f472b6; } .s-age { --c: #2dd4bf; }
  .s-r0 { --c: #fbbf24; } .s-r1 { --c: #f87171; } .s-r2 { --c: #60a5fa; } .s-r3 { --c: #4ade80; } .s-r4 { --c: #a78bfa; } .s-r5 { --c: #22d3ee; }
  .s-ref, .s-fit { --c: #6b7280; } .s-percap { --c: #60a5fa; }
}
</style>
<h1>Earth</h1>
<p class="lede">The air, the water and the people, on one page, and where they meet.</p>
<nav>{{range .Parts}}<a href="#{{.ID}}">{{.Title}}</a>{{end}}<a href="#sources">Sources</a></nav>
{{range .Parts}}<section id="{{.ID}}">
<h2>{{.Title}}</h2>
<p class="lede">{{.Lede}}</p>
{{with .Stats}}<dl class="stats">{{range .}}<div><dt>{{.Label}}</dt><dd>{{.Value}}</dd>{{with .Note}}<dd class="note">{{.}}</dd>{{end}}</div>{{end}}</dl>
{{else}}<p>No data yet.</p>
{{end}}{{range .Groups}}{{with .Title}}<h3>{{.}}</h3>
{{end}}{{range .Charts}}{{.HTML}}
{{end}}{{end}}{{range .Tables}}<h3>{{.Title}}</h3>
<table>
<thead><tr>{{range .Head}}<th>{{.}}</th>{{end}}</tr></thead>
<tbody>
{{range .Rows}}<tr>{{range .}}<td>{{.}}</td>{{end}}</tr>
{{end}}</tbody>
</table>
{{with .Note}}<p class="meta">{{.}}</p>
{{end}}{{end}}</section>
{{end}}<section id="sources">
<h2>Sources</h2>
<ul class="sources">
{{range .Sources}}<li><a href="{{.Page}}">{{.Title}}</a>, {{.Publisher}} · <a href="{{.URL}}">file</a>
<div class="meta">{{if .Missing}}not {{if .Bucket}}in the {{.Bucket}} bucket{{else}}stored{{end}} yet{{else}}{{if .Bucket}}read from <span class="key-name">{{.Bucket}}/{{.Key}}</span>{{if not .Stored.IsZero}}, this copy since <time datetime="{{iso .Stored}}">{{date .Stored}}</time>{{end}}{{else}}stored as <span class="key-name">{{.Key}}</span>{{if not .Stored.IsZero}} on <time datetime="{{iso .Stored}}">{{date .Stored}}</time>{{end}}{{with .LastModified}}, last modified {{.}}{{end}}{{end}}{{end}}</div></li>
{{end}}</ul>
</section>
<footer>Built {{date .Generated}} by earth-sync, a featherd example. The UN's population data is CC BY 3.0 IGO, and Our World in Data's CC BY; NASA's, NOAA's, NSIDC's and USGS's are US government works; PSMSL's, the Met Office's and HOT's are used with credit, as their pages ask.</footer>
</html>
`))
