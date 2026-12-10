package main

import (
	"fmt"
	"html"
	"html/template"
	"math"
	"strconv"
	"strings"
)

// Charts are inline SVG drawn when the page is written, so the page is
// static HTML with no script. x is in decimal years: a month is drawn at
// its middle (2026 + (m-0.5)/12) and a year's total or mean at mid-year.
// A scatter chart sets XFormat, and its x is whatever that formats.

type point struct{ X, Y float64 }

type line struct {
	Label  string // in the legend, with the newest value
	Class  string // its colour
	Thin   bool   // drawn lighter, behind, such as monthly noise
	Dashed bool   // a projection rather than a measurement
	Dots   bool   // a dot per point, for a scatter chart, rather than a line
	Points []point
	Tips   []string // with Dots: each point's tooltip
}

// band is a span of x with a tooltip, one per year.
type band struct {
	X0, X1 float64
	Title  string
}

type chart struct {
	Title    string
	Caption  string
	Lines    []line
	Bands    []band
	Format   func(float64) string // the y axis and legend
	XFormat  func(float64) string // the x axis, for a scatter chart; years if nil
	XLabel   string               // what x is, for a scatter chart
	Zero     bool                 // draw y = 0, for anomalies
	FromZero bool                 // start the y axis at 0, for totals
}

const (
	chartW, chartH         = 720, 260
	padL, padR, padT, padB = 52, 10, 10, 24
)

func monthX(year, month int) float64 { return float64(year) + (float64(month)-0.5)/12 }
func yearX(year int) float64         { return float64(year) + 0.5 }

func (c chart) HTML() template.HTML {
	var b strings.Builder
	b.WriteString(`<figure class="chart">`)
	fmt.Fprintf(&b, `<figcaption><strong>%s</strong>`, html.EscapeString(c.Title))
	if c.Caption != "" {
		b.WriteString(html.EscapeString(c.Caption))
	}
	b.WriteString(`</figcaption>`)

	xmin, xmax, ymin, ymax := math.Inf(1), math.Inf(-1), math.Inf(1), math.Inf(-1)
	for _, l := range c.Lines {
		for _, p := range l.Points {
			xmin, xmax = math.Min(xmin, p.X), math.Max(xmax, p.X)
			ymin, ymax = math.Min(ymin, p.Y), math.Max(ymax, p.Y)
		}
	}
	if math.IsInf(xmin, 0) {
		b.WriteString(`<p class="meta">No data yet.</p></figure>`)
		return template.HTML(b.String())
	}
	if c.FromZero {
		ymin = math.Min(ymin, 0)
	}
	var xticks []float64
	if c.XFormat != nil {
		xticks = ticks(xmin, xmax, 6)
		xmin, xmax = xticks[0], xticks[len(xticks)-1]
	} else {
		xmin, xmax = math.Floor(xmin), math.Ceil(xmax)
		xticks = ticks(xmin, xmax, 8)
	}
	if xmax == xmin {
		xmax++
	}
	yticks := ticks(ymin, ymax, 5)
	ymin, ymax = yticks[0], yticks[len(yticks)-1]
	if ymax == ymin {
		ymax = ymin + 1
	}
	sx := func(x float64) float64 { return padL + (x-xmin)/(xmax-xmin)*(chartW-padL-padR) }
	sy := func(y float64) float64 { return padT + (ymax-y)/(ymax-ymin)*(chartH-padT-padB) }

	fmt.Fprintf(&b, `<svg viewBox="0 0 %d %d" role="img" aria-label="%s">`, chartW, chartH, html.EscapeString(c.Title))
	for _, y := range yticks {
		fmt.Fprintf(&b, `<line class="grid" x1="%d" x2="%d" y1="%.1f" y2="%.1f"/>`, padL, chartW-padR, sy(y), sy(y))
		fmt.Fprintf(&b, `<text class="axis" x="%d" y="%.1f" text-anchor="end" dy="0.35em">%s</text>`, padL-6, sy(y), html.EscapeString(c.Format(y)))
	}
	if c.Zero && ymin < 0 && ymax > 0 {
		fmt.Fprintf(&b, `<line class="zero" x1="%d" x2="%d" y1="%.1f" y2="%.1f"/>`, padL, chartW-padR, sy(0), sy(0))
	}
	for _, x := range xticks {
		if x < xmin || x > xmax {
			continue
		}
		label := strconv.Itoa(int(x))
		if c.XFormat != nil {
			label = c.XFormat(x)
		}
		fmt.Fprintf(&b, `<text class="axis" x="%.1f" y="%d" text-anchor="middle">%s</text>`, sx(x), chartH-6, html.EscapeString(label))
	}
	for _, thin := range []bool{true, false} {
		for _, l := range c.Lines {
			if l.Thin != thin || len(l.Points) == 0 {
				continue
			}
			cls := l.Class
			if l.Thin {
				cls += " thin"
			}
			if l.Dashed {
				cls += " proj"
			}
			if l.Dots {
				for i, p := range l.Points {
					fmt.Fprintf(&b, `<circle class="%s" cx="%.1f" cy="%.1f" r="3">`, html.EscapeString(cls), sx(p.X), sy(p.Y))
					if i < len(l.Tips) {
						fmt.Fprintf(&b, `<title>%s</title>`, html.EscapeString(l.Tips[i]))
					}
					b.WriteString(`</circle>`)
				}
				continue
			}
			fmt.Fprintf(&b, `<polyline class="%s" points="`, html.EscapeString(cls))
			for i, p := range l.Points {
				if i > 0 {
					b.WriteByte(' ')
				}
				fmt.Fprintf(&b, "%.1f,%.1f", sx(p.X), sy(p.Y))
			}
			b.WriteString(`"/>`)
		}
	}
	for _, bd := range c.Bands {
		x0, x1 := math.Max(bd.X0, xmin), math.Min(bd.X1, xmax)
		if x1 <= x0 {
			continue
		}
		fmt.Fprintf(&b, `<rect class="hover" x="%.1f" y="%d" width="%.1f" height="%d"><title>%s</title></rect>`,
			sx(x0), padT, sx(x1)-sx(x0), chartH-padT-padB, html.EscapeString(bd.Title))
	}
	if c.XLabel != "" {
		fmt.Fprintf(&b, `<text class="axis" x="%d" y="%d" text-anchor="end">%s</text>`, chartW-padR, chartH-padB-6, html.EscapeString(c.XLabel))
	}
	b.WriteString(`</svg><ul class="legend">`)
	for _, l := range c.Lines {
		// A projection continues a measured line, whose label covers both.
		if len(l.Points) == 0 || l.Label == "" {
			continue
		}
		key := "key"
		if l.Dots {
			key = "key dot"
		} else if l.Dashed {
			key = "key dash"
		}
		fmt.Fprintf(&b, `<li class="%s"><span class="%s"></span>%s</li>`, html.EscapeString(l.Class), key, html.EscapeString(l.Label))
	}
	b.WriteString(`</ul></figure>`)
	return template.HTML(b.String())
}

// ticks returns round values from at or below lo to at or above hi, about
// n steps apart: a step of 1, 2, 2.5 or 5 times a power of ten.
func ticks(lo, hi float64, n int) []float64 {
	if hi <= lo {
		return []float64{lo, lo + 1}
	}
	raw := (hi - lo) / float64(n)
	mag := math.Pow(10, math.Floor(math.Log10(raw)))
	step := mag * 10
	for _, m := range []float64{1, 2, 2.5, 5, 10} {
		if raw <= m*mag {
			step = m * mag
			break
		}
	}
	var out []float64
	for v := math.Floor(lo/step) * step; v < hi+step/2; v += step {
		// Round away float drift, so 0.30000000000000004 prints as 0.3.
		out = append(out, math.Round(v/step)*step)
	}
	if out[len(out)-1] < hi {
		out = append(out, out[len(out)-1]+step)
	}
	return out
}

// fixed formats with d decimals, and a sign if signed; "−" is the minus
// sign rather than a hyphen.
func fixed(v float64, d int, signed bool) string {
	s := strconv.FormatFloat(v, 'f', d, 64)
	if s == "-"+strconv.FormatFloat(0, 'f', d, 64) {
		s = s[1:]
	}
	if strings.HasPrefix(s, "-") {
		return "−" + s[1:]
	}
	if signed && v > 0 && strings.Trim(s, "0.") != "" {
		return "+" + s
	}
	return s
}

// grouped formats a whole number with thin spaces between thousands.
func grouped(v float64) string {
	s := strconv.FormatFloat(math.Abs(math.Round(v)), 'f', 0, 64)
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteRune(' ')
		}
		b.WriteRune(r)
	}
	if v < 0 && s != "0" {
		return "−" + b.String()
	}
	return b.String()
}
