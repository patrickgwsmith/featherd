package main

import (
	"bytes"
	"fmt"
	"html/template"
	"math"
	"sort"
	"time"
)

// topEmitters is how many countries the table lists.
const topEmitters = 15

// emissionsFrom is the first year the emissions chart draws.
const emissionsFrom = 1850

var monthNames = [...]string{"", "Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}

func monthName(m monthly) string { return fmt.Sprintf("%s %d", monthNames[m.Month], m.Year) }

// stat is one headline number.
type stat struct {
	Label, Value, Note string
}

type emitter struct {
	Rank                                 int
	Name, CO2, PerCapita, Share, Methane string
}

type sourceInfo struct {
	source
	Key          string
	LastModified string
	Stored       time.Time
	Missing      bool
}

type pageData struct {
	Stats       []stat
	Charts      []chart
	Year        int
	MethaneYear int
	Emitters    []emitter
	Sources     []sourceInfo
	Generated   time.Time
}

// renderPage draws view/index.html from whichever sources have a copy.
func renderPage(d *datasets, sources []source, st state, now time.Time) ([]byte, error) {
	p := pageData{Generated: now}
	if t := d.Temp; t != nil {
		p.Stats = append(p.Stats, tempStats(t)...)
		p.Charts = append(p.Charts, tempChart(t))
	}
	if g := d.CO2; g != nil {
		p.Stats = append(p.Stats, gasStat("CO₂ at Mauna Loa", g, 2, "ppm"))
		p.Charts = append(p.Charts, gasChart("Carbon dioxide at Mauna Loa, Hawaii", "parts per million, monthly mean and with the seasonal cycle removed (NOAA GML)", g, "s-co2", "ppm", "deseasonalized"))
	}
	if g := d.CH4; g != nil {
		p.Stats = append(p.Stats, gasStat("CH₄, global mean", g, 1, "ppb"))
		p.Charts = append(p.Charts, gasChart("Methane, global marine surface mean", "parts per billion, monthly mean and trend (NOAA GML)", g, "s-ch4", "ppb", "trend"))
	}
	if o := d.OWID; o != nil {
		p.Stats = append(p.Stats, owidStats(o)...)
		p.Charts = append(p.Charts, emissionsChart(o))
		p.Year, p.MethaneYear = o.Year, o.MethaneYear
		p.Emitters = emitters(o)
	}
	for _, src := range sources {
		s := st.Sources[src.Name]
		p.Sources = append(p.Sources, sourceInfo{source: src, Key: src.refKey(), LastModified: s.LastModified, Stored: s.Stored, Missing: s.SHA256 == ""})
	}
	var b bytes.Buffer
	if err := pageTmpl.Execute(&b, p); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func tempStats(t *tempData) []stat {
	var out []stat
	if n := len(t.Annual); n > 0 {
		last := t.Annual[n-1]
		warmest := last
		for _, a := range t.Annual {
			if a.Value > warmest.Value {
				warmest = a
			}
		}
		out = append(out, stat{fmt.Sprintf("Global temperature, %d", last.Year), fixed(last.Value, 2, true) + " °C",
			fmt.Sprintf("vs 1951–1980; warmest year %d at %s °C", warmest.Year, fixed(warmest.Value, 2, true))})
	}
	if n := len(t.Monthly); n > 0 {
		last := t.Monthly[n-1]
		out = append(out, stat{"Global temperature, " + monthName(last), fixed(last.Value, 2, true) + " °C", "vs 1951–1980, the newest month"})
	}
	return out
}

// yearAgo finds the same month a year before the last one.
func yearAgo(ms []monthly) (monthly, bool) {
	last := ms[len(ms)-1]
	for i := len(ms) - 1; i >= 0; i-- {
		if ms[i].Year == last.Year-1 && ms[i].Month == last.Month {
			return ms[i], true
		}
	}
	return monthly{}, false
}

func gasStat(label string, g *gasData, digits int, unit string) stat {
	last := g.Monthly[len(g.Monthly)-1]
	s := stat{Label: label + ", " + monthName(last), Value: fixed(last.Value, digits, false) + " " + unit}
	if prev, ok := yearAgo(g.Monthly); ok {
		s.Note = fmt.Sprintf("%s %s on %s", fixed(last.Value-prev.Value, digits, true), unit, monthName(prev))
	}
	return s
}

func owidStats(o *owidData) []stat {
	co2 := o.CO2[len(o.CO2)-1]
	out := []stat{{fmt.Sprintf("CO₂ emitted, %d", co2.Year), fixed(co2.Value/1000, 1, false) + " Gt", "fossil fuels and industry, worldwide"}}
	if len(o.CO2) > 1 {
		prev := o.CO2[len(o.CO2)-2]
		out[0].Note += fmt.Sprintf("; %s%% on %d", fixed((co2.Value/prev.Value-1)*100, 1, true), prev.Year)
	}
	if n := len(o.Methane); n > 0 {
		m := o.Methane[n-1]
		out = append(out, stat{fmt.Sprintf("Methane emitted, %d", m.Year), fixed(m.Value/1000, 1, false) + " Gt CO₂e", "all sources, worldwide, as CO₂ over 100 years"})
	}
	return out
}

func tempChart(t *tempData) chart {
	c := chart{
		Title: "Global surface temperature", Caption: "°C above or below the 1951–1980 mean, monthly and yearly (NASA GISTEMP v4)",
		Format: func(v float64) string { return fixed(v, 1, true) },
		Zero:   true,
	}
	m := line{Class: "s-temp", Thin: true}
	for _, x := range t.Monthly {
		m.Points = append(m.Points, point{monthX(x.Year, x.Month), x.Value})
	}
	if n := len(t.Monthly); n > 0 {
		m.Label = fmt.Sprintf("Monthly, %s: %s °C", monthName(t.Monthly[n-1]), fixed(t.Monthly[n-1].Value, 2, true))
	}
	a := line{Class: "s-temp"}
	byYear := map[int]float64{}
	for _, x := range t.Annual {
		a.Points = append(a.Points, point{yearX(x.Year), x.Value})
		byYear[x.Year] = x.Value
	}
	if n := len(t.Annual); n > 0 {
		a.Label = fmt.Sprintf("Yearly, %d: %s °C", t.Annual[n-1].Year, fixed(t.Annual[n-1].Value, 2, true))
	}
	c.Lines = []line{m, a}
	c.Bands = yearBands(t.Monthly, func(y int) string {
		if v, ok := byYear[y]; ok {
			return fmt.Sprintf("%d: %s °C", y, fixed(v, 2, true))
		}
		return ""
	}, func(v float64) string { return fixed(v, 2, true) + " °C" })
	return c
}

func gasChart(title, caption string, g *gasData, class, unit, trendName string) chart {
	digits := 1
	if unit == "ppm" {
		digits = 2
	}
	c := chart{Title: title, Caption: caption, Format: func(v float64) string { return fixed(v, 0, false) }}
	m := line{Class: class, Thin: true}
	for _, x := range g.Monthly {
		m.Points = append(m.Points, point{monthX(x.Year, x.Month), x.Value})
	}
	last := g.Monthly[len(g.Monthly)-1]
	m.Label = fmt.Sprintf("Monthly, %s: %s %s", monthName(last), fixed(last.Value, digits, false), unit)
	t := line{Class: class}
	for _, x := range g.Trend {
		t.Points = append(t.Points, point{monthX(x.Year, x.Month), x.Value})
	}
	if n := len(g.Trend); n > 0 {
		t.Label = fmt.Sprintf("%s, %s: %s %s", upperFirst(trendName), monthName(g.Trend[n-1]), fixed(g.Trend[n-1].Value, digits, false), unit)
	}
	c.Lines = []line{m, t}
	c.Bands = yearBands(g.Monthly, func(int) string { return "" }, func(v float64) string { return fixed(v, digits, false) + " " + unit })
	return c
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return string(s[0]-'a'+'A') + s[1:]
}

// yearBands makes one tooltip per year of monthly data: the year's line
// from head, else its mean of the months present, and its range.
func yearBands(ms []monthly, head func(int) string, format func(float64) string) []band {
	var out []band
	for i := 0; i < len(ms); {
		j, y := i, ms[i].Year
		lo, hi, sum := math.Inf(1), math.Inf(-1), 0.0
		for ; j < len(ms) && ms[j].Year == y; j++ {
			lo, hi, sum = math.Min(lo, ms[j].Value), math.Max(hi, ms[j].Value), sum+ms[j].Value
		}
		title := head(y)
		if title == "" {
			title = fmt.Sprintf("%d: mean %s", y, format(sum/float64(j-i)))
			if j-i < 12 {
				title += fmt.Sprintf(" (%d months)", j-i)
			}
		}
		title += fmt.Sprintf("\nmonthly %s to %s", format(lo), format(hi))
		out = append(out, band{float64(y), float64(y + 1), title})
		i = j
	}
	return out
}

func emissionsChart(o *owidData) chart {
	gt := func(v float64) string { return fixed(v/1000, 0, false) }
	c := chart{
		Title: "Greenhouse gas emissions, worldwide", Caption: "billion tonnes a year since 1850; methane as CO₂ equivalent over 100 years (Our World in Data)",
		Format: gt, FromZero: true,
	}
	co2 := line{Class: "s-co2"}
	byYear := map[int][2]float64{}
	for _, a := range o.CO2 {
		// OWID's CO₂ goes back to 1750, its methane to 1850; before 1850
		// the line is flat against the axis.
		if a.Year < emissionsFrom {
			continue
		}
		co2.Points = append(co2.Points, point{yearX(a.Year), a.Value})
		byYear[a.Year] = [2]float64{a.Value, math.NaN()}
	}
	last := o.CO2[len(o.CO2)-1]
	co2.Label = fmt.Sprintf("CO₂ from fossil fuels and industry, %d: %s Gt", last.Year, fixed(last.Value/1000, 1, false))
	ch4 := line{Class: "s-ch4"}
	for _, a := range o.Methane {
		ch4.Points = append(ch4.Points, point{yearX(a.Year), a.Value})
		v := byYear[a.Year]
		if _, ok := byYear[a.Year]; !ok {
			v[0] = math.NaN()
		}
		v[1] = a.Value
		byYear[a.Year] = v
	}
	if n := len(o.Methane); n > 0 {
		ch4.Label = fmt.Sprintf("Methane, %d: %s Gt CO₂e", o.Methane[n-1].Year, fixed(o.Methane[n-1].Value/1000, 1, false))
	}
	c.Lines = []line{co2, ch4}
	years := make([]int, 0, len(byYear))
	for y := range byYear {
		years = append(years, y)
	}
	sort.Ints(years)
	for _, y := range years {
		v := byYear[y]
		title := fmt.Sprintf("%d", y)
		if !math.IsNaN(v[0]) {
			title += fmt.Sprintf("\nCO₂ %s Gt", fixed(v[0]/1000, 2, false))
		}
		if !math.IsNaN(v[1]) {
			title += fmt.Sprintf("\nmethane %s Gt CO₂e", fixed(v[1]/1000, 2, false))
		}
		c.Bands = append(c.Bands, band{float64(y), float64(y + 1), title})
	}
	return c
}

// emitters lists the countries emitting the most CO₂ in the newest year.
func emitters(o *owidData) []emitter {
	cs := make([]countryYear, 0, len(o.Countries))
	for _, c := range o.Countries {
		if !math.IsNaN(c.CO2) {
			cs = append(cs, c)
		}
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].CO2 > cs[j].CO2 })
	if len(cs) > topEmitters {
		cs = cs[:topEmitters]
	}
	opt := func(v float64, f func(float64) string) string {
		if math.IsNaN(v) {
			return "–"
		}
		return f(v)
	}
	var out []emitter
	for i, c := range cs {
		m, ok := o.MethaneByISO[c.ISO]
		if !ok {
			m = math.NaN()
		}
		out = append(out, emitter{
			Rank: i + 1, Name: c.Name,
			CO2:       grouped(c.CO2),
			PerCapita: opt(c.CO2PerCapita, func(v float64) string { return fixed(v, 1, false) }),
			Share:     opt(c.Share, func(v float64) string { return fixed(v, 1, false) + "%" }),
			Methane:   opt(m, grouped),
		})
	}
	return out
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
<title>Atmosphere</title>
<style>
body { font: 16px/1.5 system-ui, sans-serif; max-width: 52rem; margin: 2rem auto; padding: 0 1rem; color: #222; }
a { color: #0645ad; text-decoration: none; }
h1 { margin-bottom: 0.25rem; }
h2 { font-size: 1.1rem; margin: 2rem 0 0.5rem; }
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
.chart polyline { fill: none; stroke-width: 2; stroke-linejoin: round; }
.chart polyline.thin { stroke-width: 0.75; opacity: 0.4; }
.chart .grid { stroke: #e5e7eb; }
.chart .zero { stroke: #9ca3af; }
.chart .axis { fill: #888; font-size: 11px; }
.chart .hover { fill: transparent; }
.chart .hover:hover { fill: rgba(127, 127, 127, 0.15); }
.legend { list-style: none; margin: 0.25rem 0 0; padding: 0; display: flex; flex-wrap: wrap; gap: 0.25rem 1rem; font-size: 0.85rem; }
.legend .key { display: inline-block; width: 0.9em; height: 0.2em; margin-right: 0.35em; vertical-align: middle; background: currentColor; }
.s-temp { stroke: #dc2626; color: #dc2626; } .s-co2 { stroke: #2563eb; color: #2563eb; } .s-ch4 { stroke: #d97706; color: #d97706; }
table { border-collapse: collapse; width: 100%; font-size: 0.9rem; font-variant-numeric: tabular-nums; }
th, td { padding: 0.3rem 0.5rem; border-bottom: 1px solid #ddd; text-align: right; }
th:nth-child(2), td:nth-child(2) { text-align: left; }
th { font-weight: 600; vertical-align: bottom; }
.sources li { margin-bottom: 0.4rem; }
.key-name { font-family: ui-monospace, monospace; font-size: 0.8rem; }
footer { font-size: 0.8rem; margin-top: 2rem; }
@media (prefers-color-scheme: dark) { body { background: #111; color: #ddd; } a { color: #8ab4f8; } .chart figcaption strong { color: #ddd; } .stats div, th, td { border-color: #333; } .chart .grid { stroke: #333; } .s-temp { stroke: #f87171; color: #f87171; } .s-co2 { stroke: #60a5fa; color: #60a5fa; } .s-ch4 { stroke: #fbbf24; color: #fbbf24; } }
</style>
<h1>Atmosphere</h1>
<p class="lede">Global temperature, carbon dioxide and methane, from NASA, NOAA and Our World in Data.</p>
{{with .Stats}}<dl class="stats">{{range .}}<div><dt>{{.Label}}</dt><dd>{{.Value}}</dd>{{with .Note}}<dd class="note">{{.}}</dd>{{end}}</div>{{end}}</dl>
{{else}}<p>No data yet.</p>
{{end}}{{range .Charts}}{{.HTML}}
{{end}}{{with .Emitters}}<h2>Largest CO₂ emitters, {{$.Year}}</h2>
<table>
<thead><tr><th>#</th><th>Country</th><th>CO₂, Mt</th><th>t per person</th><th>Share of world</th><th>Methane, {{$.MethaneYear}}, Mt CO₂e</th></tr></thead>
<tbody>
{{range .}}<tr><td>{{.Rank}}</td><td>{{.Name}}</td><td>{{.CO2}}</td><td>{{.PerCapita}}</td><td>{{.Share}}</td><td>{{.Methane}}</td></tr>
{{end}}</tbody>
</table>
<p class="meta">CO₂ from fossil fuels and industry, not land use. International aviation and shipping count towards the world total but not any country.</p>
{{end}}<h2>Sources</h2>
<ul class="sources">
{{range .Sources}}<li><a href="{{.Page}}">{{.Title}}</a>, {{.Publisher}} · <a href="{{.URL}}">file</a>
<div class="meta">{{if .Missing}}not stored yet{{else}}stored as <span class="key-name">{{.Key}}</span>{{if not .Stored.IsZero}} on <time datetime="{{iso .Stored}}">{{date .Stored}}</time>{{end}}{{with .LastModified}}, last modified {{.}}{{end}}{{end}}</div></li>
{{end}}</ul>
<footer>Built {{date .Generated}} by atmosphere-sync, a featherd example. Our World in Data's data is CC BY; NASA's and NOAA's are public domain.</footer>
</html>
`))
