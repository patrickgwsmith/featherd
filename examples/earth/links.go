package main

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// linksPart is where the parts meet: figures drawn from two sources at
// once, each matched year by year.
func linksPart(d *datasets) part {
	p := part{ID: "links", Title: "Connections", Lede: "Where the air, the water and the people meet: each chart pairs two of the files above, year by year. A correlation alone doesn't say which way cause runs; the captions say what's known to."}

	var co2Air, co2Sea, phSea []annual
	if d.CO2 != nil {
		co2Air = annualOf(d.CO2.Monthly, 12)
	}
	if d.PH != nil {
		phs, pco2 := hotPoints(d.PH)
		phSea = annualOf(monthlyOfPoints(phs), 5)
		co2Sea = annualOf(monthlyOfPoints(pco2), 5)
	}

	// CO₂ in the air and the sea.
	if d.CO2 != nil && d.PH != nil {
		if f, ok := fitYears(co2Air, co2Sea); ok {
			p.Stats = append(p.Stats, stat{"Seawater CO₂ per ppm in the air", fixed(f.slope, 2, true) + " µatm",
				fmt.Sprintf("yearly means at ALOHA and Mauna Loa, %d–%d; r = %s: the surface ocean keeps pace with the air", f.from, f.to, fixed(f.r, 2, false))})
		}
		if f, ok := fitYears(co2Air, phSea); ok {
			p.Stats = append(p.Stats, stat{"Ocean pH per 100 ppm of CO₂", fixed(f.slope*100, 3, true),
				fmt.Sprintf("yearly means, %d–%d; r = %s: CO₂ dissolves into carbonic acid", f.from, f.to, fixed(f.r, 2, false))})
		}
		c := chart{Title: "Carbon dioxide in the air and in the sea", Caption: "CO₂ at Mauna Loa in ppm, deseasonalized (NOAA GML), and dissolved in the surface water at Station ALOHA, 100 km away, as partial pressure in µatm, by month and year (HOT); at sea level the two scales nearly match",
			Format: func(v float64) string { return fixed(v, 0, false) }}
		air := line{Class: "s-co2", Label: lastLabel("Air", d.CO2.Trend, "ppm", 1)}
		for _, m := range d.CO2.Trend {
			air.Points = append(air.Points, point{monthX(m.Year, m.Month), m.Value})
		}
		_, pco2 := hotPoints(d.PH)
		sea := line{Class: "s-ph", Thin: true}
		for _, m := range monthlyOfPoints(pco2) {
			sea.Points = append(sea.Points, point{monthX(m.Year, m.Month), m.Value})
		}
		seaYear := line{Class: "s-ph", Points: yearlyPoints(co2Sea)}
		if n := len(co2Sea); n > 0 {
			seaYear.Label = fmt.Sprintf("Sea, %d: %s µatm", co2Sea[n-1].Year, fixed(co2Sea[n-1].Value, 0, false))
		}
		c.Lines = []line{air, sea, seaYear}
		c.Bands = pairBands([]string{"air", "sea"}, []func(float64) string{
			func(v float64) string { return fixed(v, 1, false) + " ppm" },
			func(v float64) string { return fixed(v, 0, false) + " µatm" },
		}, co2Air, co2Sea)
		p.add("Carbon dioxide and acidity", c)
		p.add("Carbon dioxide and acidity", scatter("Ocean pH against CO₂ in the air",
			"each year's mean pH at ALOHA against its mean CO₂ at Mauna Loa, and the straight line that fits best (HOT, NOAA GML)", "s-ph",
			co2Air, phSea, "CO₂ in the air, ppm",
			func(v float64) string { return fixed(v, 0, false) }, func(v float64) string { return fixed(v, 2, false) },
			func(y int, x, v float64) string {
				return fmt.Sprintf("%d: %s ppm, pH %s", y, fixed(x, 1, false), fixed(v, 3, false))
			}))
	}

	// Air and sea temperature, and the ice.
	var air []annual
	if d.Temp != nil {
		air = d.Temp.Annual
	}
	if d.Temp != nil && d.SST != nil {
		base := baseline(air, 1961, 1990)
		rebased := make([]annual, len(air))
		for i, a := range air {
			rebased[i] = annual{a.Year, a.Value - base}
		}
		sea := annualOf(d.SST, 12)
		if f, ok := fitYears(rebased, sea); ok {
			p.Stats = append(p.Stats, stat{"Sea surface warming per °C of global warming", fixed(f.slope, 2, false) + " °C",
				fmt.Sprintf("yearly, %d–%d; r = %s: the sea warms more slowly than the land", f.from, f.to, fixed(f.r, 2, false))})
		}
		c := chart{Title: "Global and sea surface temperature", Caption: "°C against each one's 1961–1990 mean, yearly: land and sea together (NASA GISTEMP v4) and the sea surface alone (Met Office HadSST4)",
			Format: func(v float64) string { return fixed(v, 1, true) }, Zero: true}
		c.Lines = []line{
			{Class: "s-temp", Points: yearlyPoints(rebased), Label: lastAnnual("Land and sea", rebased, degC)},
			{Class: "s-sst", Points: yearlyPoints(sea), Label: lastAnnual("Sea surface", sea, degC)},
		}
		c.Bands = pairBands([]string{"land and sea", "sea surface"}, []func(float64) string{degC.fmt, degC.fmt}, rebased, sea)
		p.add("Temperature and ice", c)
	}
	if d.Temp != nil && d.IceN != nil {
		ice := annualOfDaily(d.IceN)
		if f, ok := fitYears(air, ice); ok {
			p.Stats = append(p.Stats, stat{"Arctic sea ice per °C of global warming", unit{"M km²", 2, true, false}.fmt(f.slope),
				fmt.Sprintf("yearly mean extent against global temperature, %d–%d; r = %s", f.from, f.to, fixed(f.r, 2, false))})
		}
		p.add("Temperature and ice", scatter("Arctic sea ice against global temperature",
			"each year's mean Arctic sea ice extent in million km² (NSIDC) against its global temperature in °C against 1951–1980 (NASA GISTEMP v4), and the straight line that fits best", "s-arctic",
			air, ice, "global temperature, °C",
			func(v float64) string { return fixed(v, 1, true) }, func(v float64) string { return fixed(v, 1, false) },
			func(y int, x, v float64) string {
				return fmt.Sprintf("%d: %s °C, %s M km²", y, fixed(x, 2, true), fixed(v, 2, false))
			}))
	}

	// Emissions per person.
	if d.OWID != nil && d.Pop != nil {
		pop := map[int]float64{}
		for _, y := range d.Pop.World {
			pop[y.Year] = y.Pop
		}
		var per []annual
		for _, a := range d.OWID.CO2 {
			if v, ok := pop[a.Year]; ok && v > 0 {
				// Mt over thousands of people is thousands of tonnes each.
				per = append(per, annual{a.Year, a.Value / v * 1000})
			}
		}
		if n := len(per); n > 1 {
			hi := per[0]
			for _, a := range per {
				if a.Value > hi.Value {
					hi = a
				}
			}
			p.Stats = append(p.Stats, stat{fmt.Sprintf("CO₂ emitted per person, %d", per[n-1].Year), fixed(per[n-1].Value, 2, false) + " t",
				fmt.Sprintf("the world's fossil and industrial CO₂ over its people; %s t in %d, the most %s t in %d", fixed(per[0].Value, 2, false), per[0].Year, fixed(hi.Value, 2, false), hi.Year)})
			tonnes := unit{"t", 2, false, false}
			c := chart{Title: "CO₂ emitted per person, worldwide", Caption: "tonnes a year: fossil fuels and industry (Our World in Data) over the world's population (UN WPP 2024)",
				Format: func(v float64) string { return fixed(v, 0, false) }, FromZero: true}
			c.Lines = []line{{Class: "s-percap", Points: yearlyPoints(per), Label: lastAnnual("Per person", per, tonnes)}}
			c.Bands = pairBands([]string{"per person"}, []func(float64) string{tonnes.fmt}, per)
			p.add("Emissions and people", c)
		}
	}
	return p
}

// fit is a least-squares line through years matched in two series.
type fit struct {
	slope, intercept, r float64
	from, to, n         int
}

// matched pairs x's and y's values in the years both have.
func matched(xs, ys []annual) (years []int, ps []point) {
	byYear := map[int]float64{}
	for _, a := range ys {
		byYear[a.Year] = a.Value
	}
	for _, a := range xs {
		if v, ok := byYear[a.Year]; ok {
			years = append(years, a.Year)
			ps = append(ps, point{a.Value, v})
		}
	}
	return years, ps
}

// fitYears fits y against x over the years both have, if there are ten.
func fitYears(xs, ys []annual) (fit, bool) {
	years, ps := matched(xs, ys)
	if len(ps) < 10 {
		return fit{}, false
	}
	n := float64(len(ps))
	var sx, sy float64
	for _, p := range ps {
		sx, sy = sx+p.X, sy+p.Y
	}
	mx, my := sx/n, sy/n
	var sxx, syy, sxy float64
	for _, p := range ps {
		dx, dy := p.X-mx, p.Y-my
		sxx, syy, sxy = sxx+dx*dx, syy+dy*dy, sxy+dx*dy
	}
	if sxx == 0 || syy == 0 {
		return fit{}, false
	}
	b := sxy / sxx
	return fit{b, my - b*mx, sxy / math.Sqrt(sxx*syy), years[0], years[len(years)-1], len(ps)}, true
}

// scatter draws a dot per year both series have, y against x, and the
// fitted line across them.
func scatter(title, caption, class string, xs, ys []annual, xLabel string, xFmt, yFmt func(float64) string, tip func(int, float64, float64) string) chart {
	c := chart{Title: title, Caption: caption, Format: yFmt, XFormat: xFmt, XLabel: xLabel}
	years, ps := matched(xs, ys)
	dots := line{Class: class, Dots: true, Points: ps}
	for i, y := range years {
		dots.Tips = append(dots.Tips, tip(y, ps[i].X, ps[i].Y))
	}
	if n := len(years); n > 0 {
		dots.Label = fmt.Sprintf("A year, %d to %d", years[0], years[n-1])
	}
	c.Lines = []line{dots}
	if f, ok := fitYears(xs, ys); ok {
		lo, hi := math.Inf(1), math.Inf(-1)
		for _, p := range ps {
			lo, hi = math.Min(lo, p.X), math.Max(hi, p.X)
		}
		c.Lines = append(c.Lines, line{Class: "s-fit", Points: []point{{lo, f.intercept + f.slope*lo}, {hi, f.intercept + f.slope*hi}},
			Label: fmt.Sprintf("Best fit, r = %s", fixed(f.r, 2, false))})
	}
	return c
}

func yearlyPoints(as []annual) []point {
	ps := make([]point, len(as))
	for i, a := range as {
		ps[i] = point{yearX(a.Year), a.Value}
	}
	return ps
}

func lastAnnual(name string, as []annual, u unit) string {
	if len(as) == 0 {
		return ""
	}
	a := as[len(as)-1]
	return fmt.Sprintf("%s, %d: %s", name, a.Year, u.fmt(a.Value))
}

func lastLabel(name string, ms []monthly, u string, digits int) string {
	if len(ms) == 0 {
		return ""
	}
	m := ms[len(ms)-1]
	return fmt.Sprintf("%s, %s: %s %s", name, monthName(m), fixed(m.Value, digits, false), u)
}

// pairBands is a tooltip per year with each series' value that year.
func pairBands(names []string, fmts []func(float64) string, series ...[]annual) []band {
	byYear := map[int][]string{}
	for i, as := range series {
		for _, a := range as {
			byYear[a.Year] = append(byYear[a.Year], names[i]+" "+fmts[i](a.Value))
		}
	}
	ys := make([]int, 0, len(byYear))
	for y := range byYear {
		ys = append(ys, y)
	}
	sort.Ints(ys)
	var out []band
	for _, y := range ys {
		out = append(out, band{float64(y), float64(y + 1), fmt.Sprint(y) + "\n" + strings.Join(byYear[y], "\n")})
	}
	return out
}
