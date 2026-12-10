package main

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// topCountries is how many countries the population table lists.
const topCountries = 15

// fertilityCountries are drawn against the world's fertility: the two
// most populous, the largest rich one, Africa's largest and the oldest.
var fertilityCountries = []string{"IND", "CHN", "USA", "NGA", "JPN"}

var (
	billion  = unit{"billion", 2, false, false}
	million  = unit{"M", 1, false, false}
	years    = unit{"years", 1, false, false}
	perWoman = unit{"", 2, false, false}
)

// popLine is one place's indicator, drawn solid where the UN estimates
// it and dashed where it projects it.
type popLine struct {
	Name, Class string
	Years       []popYear
	Get         func(popYear) float64
}

// at is the row for year y, or the nearest year there is.
func at(ys []popYear, y int) popYear {
	best := ys[0]
	for _, p := range ys {
		if abs(p.Year-y) < abs(best.Year-y) {
			best = p
		}
	}
	return best
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// when says whether year is the UN's estimate or its projection.
func when(year int) string {
	if year > wppLastEstimate {
		return "UN projection"
	}
	return "UN estimate"
}

// peoplePart is the UN's World Population Prospects: the world's
// population, births and deaths, fertility, lifespan and age, by region
// and for the most populous countries.
func peoplePart(d *datasets, year int) part {
	p := part{ID: "people", Title: "People", Lede: fmt.Sprintf("Population, births, fertility, lifespan and age from the UN's World Population Prospects 2024: its estimates to %d, solid, and its medium projection to 2100, dashed.", wppLastEstimate)}
	pd := d.Pop
	if pd == nil {
		return p
	}
	w := pd.World
	now, first, last := at(w, year), w[0], w[len(w)-1]
	peak := first
	for _, y := range w {
		if y.Pop > peak.Pop {
			peak = y
		}
	}
	popNote := fmt.Sprintf("%s for 1 July; %s a year", when(now.Year), unit{"M", 1, true, false}.fmt((now.Pop-at(w, now.Year-1).Pop)/1000))
	if peak.Year < last.Year {
		popNote += fmt.Sprintf("; peaks at %s in %d", billion.fmt(peak.Pop/1e6), peak.Year)
	} else {
		popNote += fmt.Sprintf("; still rising in %d", last.Year)
	}
	p.Stats = append(p.Stats,
		stat{fmt.Sprintf("World population, %d", now.Year), billion.fmt(now.Pop / 1e6), popNote},
		stat{fmt.Sprintf("Births, %d", now.Year), million.fmt(now.Births / 1000),
			fmt.Sprintf("%s per 1,000 people; %s deaths, %s per 1,000", fixed(now.CBR, 1, false), million.fmt(now.Deaths/1000), fixed(now.CDR, 1, false))},
		stat{fmt.Sprintf("Children per woman, %d", now.Year), perWoman.fmt(now.TFR),
			fmt.Sprintf("%s in %d, %s by %d; about 2.1 keeps a population level in the long run", perWoman.fmt(first.TFR), first.Year, perWoman.fmt(last.TFR), last.Year)},
		stat{fmt.Sprintf("Life expectancy at birth, %d", now.Year), years.fmt(now.LEx),
			fmt.Sprintf("%s in %d, %s by %d", years.fmt(first.LEx), first.Year, years.fmt(last.LEx), last.Year)},
		stat{fmt.Sprintf("Median age, %d", now.Year), years.fmt(now.MedianAge),
			fmt.Sprintf("half the world is older; %s in %d, %s by %d", years.fmt(first.MedianAge), first.Year, years.fmt(last.MedianAge), last.Year)},
	)

	pop := func(y popYear) float64 { return y.Pop / 1e6 }
	world := popChart("World population", "billions of people on 1 July (UN WPP 2024)", billion, 1, true,
		[]popLine{{"World", "s-world", w, pop}})
	var regions []popLine
	for i, r := range pd.Regions {
		regions = append(regions, popLine{r.Name, fmt.Sprintf("s-r%d", i), r.Years, pop})
	}
	p.add("Population", world, popChart("Population by region", "billions of people on 1 July (UN WPP 2024)", billion, 1, true, regions))
	p.add("Births and deaths", popChart("Births and deaths, worldwide", "millions a year (UN WPP 2024)", million, 0, true, []popLine{
		{"Births", "s-births", w, func(y popYear) float64 { return y.Births / 1000 }},
		{"Deaths", "s-deaths", w, func(y popYear) float64 { return y.Deaths / 1000 }},
	}))
	tfr := []popLine{{"World", "s-world", w, func(y popYear) float64 { return y.TFR }}}
	for i, iso := range fertilityCountries {
		for _, c := range pd.Countries {
			if c.ISO == iso {
				tfr = append(tfr, popLine{c.Name, fmt.Sprintf("s-r%d", i), c.Years, func(y popYear) float64 { return y.TFR }})
			}
		}
	}
	fc := popChart("Children per woman", "the total fertility rate: the children a woman would have at each age's rate that year; the grey line is 2.1 (UN WPP 2024)", perWoman, 0, true, tfr)
	fc.Lines = append([]line{{Class: "s-ref", Thin: true, Points: []point{{yearX(first.Year), 2.1}, {yearX(last.Year), 2.1}}}}, fc.Lines...)
	p.add("Fertility", fc)
	p.add("Lifespan and age", popChart("Life expectancy and median age, worldwide", "years: how long a baby born that year would live at that year's death rates, and the age half the world is older than (UN WPP 2024)", years, 0, true, []popLine{
		{"Life expectancy", "s-lex", w, func(y popYear) float64 { return y.LEx }},
		{"Median age", "s-age", w, func(y popYear) float64 { return y.MedianAge }},
	}))
	p.Tables = append(p.Tables, populous(pd, d.OWID, now.Year))
	return p
}

// popChart draws each line solid to wppLastEstimate and dashed after,
// with a tooltip per year giving every line's value.
func popChart(title, caption string, u unit, axisDigits int, fromZero bool, ls []popLine) chart {
	axis := unit{Digits: axisDigits}
	c := chart{Title: title, Caption: caption, Format: axis.num, FromZero: fromZero}
	byYear := map[int][]string{}
	for _, l := range ls {
		est, proj := line{Class: l.Class}, line{Class: l.Class, Dashed: true}
		var lastEst, lastProj popYear
		for _, y := range l.Years {
			v := l.Get(y)
			if math.IsNaN(v) {
				continue
			}
			pt := point{yearX(y.Year), v}
			if y.Year <= wppLastEstimate {
				est.Points = append(est.Points, pt)
				lastEst = y
			}
			if y.Year >= wppLastEstimate {
				proj.Points = append(proj.Points, pt)
				lastProj = y
			}
			byYear[y.Year] = append(byYear[y.Year], l.Name+" "+u.fmt(v))
		}
		switch {
		case len(est.Points) > 0 && len(proj.Points) > 1:
			est.Label = fmt.Sprintf("%s, %d: %s; %d: %s", l.Name, lastEst.Year, u.fmt(l.Get(lastEst)), lastProj.Year, u.fmt(l.Get(lastProj)))
		case len(est.Points) > 0:
			est.Label = fmt.Sprintf("%s, %d: %s", l.Name, lastEst.Year, u.fmt(l.Get(lastEst)))
		default:
			proj.Label = fmt.Sprintf("%s, %d: %s", l.Name, lastProj.Year, u.fmt(l.Get(lastProj)))
		}
		c.Lines = append(c.Lines, est, proj)
	}
	ys := make([]int, 0, len(byYear))
	for y := range byYear {
		ys = append(ys, y)
	}
	sort.Ints(ys)
	for _, y := range ys {
		head := fmt.Sprint(y)
		if y > wppLastEstimate {
			head += ", projected"
		}
		c.Bands = append(c.Bands, band{float64(y), float64(y + 1), head + "\n" + strings.Join(byYear[y], "\n")})
	}
	return c
}

// populous lists the most populous countries in year, with OWID's CO₂
// per person in its newest year where it has one.
func populous(pd *popData, o *owidData, year int) table {
	type row struct {
		name, iso string
		y         popYear
	}
	var rs []row
	for _, c := range pd.Countries {
		if y, ok := c.year(year); ok && !math.IsNaN(y.Pop) {
			rs = append(rs, row{c.Name, c.ISO, y})
		}
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].y.Pop > rs[j].y.Pop })
	rs = rs[:min(len(rs), topCountries)]
	t := table{
		Title: fmt.Sprintf("Most populous countries, %d", year),
		Head:  []string{"#", "Country", "People, M", "Growth, % a year", "Births per 1,000", "Children per woman", "Life expectancy", "Median age"},
		Note:  fmt.Sprintf("%ss from World Population Prospects 2024.", when(year)),
	}
	co2 := map[string]float64{}
	if o != nil {
		for _, c := range o.Countries {
			co2[c.ISO] = c.CO2PerCapita
		}
		t.Head = append(t.Head, fmt.Sprintf("CO₂, %d, t per person", o.Year))
		t.Note += " CO₂ from fossil fuels and industry, from Our World in Data."
	}
	for i, r := range rs {
		cells := []string{fmt.Sprint(i + 1), r.name,
			opt(r.y.Pop/1000, func(v float64) string { return fixed(v, 1, false) }),
			opt(r.y.Growth, func(v float64) string { return fixed(v, 2, true) }),
			opt(r.y.CBR, func(v float64) string { return fixed(v, 1, false) }),
			opt(r.y.TFR, func(v float64) string { return fixed(v, 2, false) }),
			opt(r.y.LEx, func(v float64) string { return fixed(v, 1, false) }),
			opt(r.y.MedianAge, func(v float64) string { return fixed(v, 1, false) }),
		}
		if o != nil {
			v, ok := co2[r.iso]
			if !ok {
				v = math.NaN()
			}
			cells = append(cells, opt(v, func(v float64) string { return fixed(v, 1, false) }))
		}
		t.Rows = append(t.Rows, cells)
	}
	return t
}
