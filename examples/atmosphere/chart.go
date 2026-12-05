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

type point struct{ X, Y float64 }

type line struct {
	Label  string // in the legend, with the newest value
	Class  string // its colour
	Thin   bool   // drawn lighter, behind, such as monthly noise
	Points []point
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
	xmin, xmax = math.Floor(xmin), math.Ceil(xmax)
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
	for _, x := range ticks(xmin, xmax, 8) {
		if x < xmin || x > xmax {
			continue
		}
		fmt.Fprintf(&b, `<text class="axis" x="%.1f" y="%d" text-anchor="middle">%d</text>`, sx(x), chartH-6, int(x))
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
	b.WriteString(`</svg><ul class="legend">`)
	for _, l := range c.Lines {
		if len(l.Points) == 0 {
			continue
		}
		fmt.Fprintf(&b, `<li class="%s"><span class="key"></span>%s</li>`, html.EscapeString(l.Class), html.EscapeString(l.Label))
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
