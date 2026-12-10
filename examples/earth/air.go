package main

import (
	"fmt"
	"math"
	"sort"
)

// topEmitters is how many countries the table lists.
const topEmitters = 15

// emissionsFrom is the first year the emissions chart draws.
const emissionsFrom = 1850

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
func emitters(o *owidData) table {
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
	t := table{
		Title: fmt.Sprintf("Largest CO₂ emitters, %d", o.Year),
		Head:  []string{"#", "Country", "CO₂, Mt", "t per person", "Share of world", fmt.Sprintf("Methane, %d, Mt CO₂e", o.MethaneYear)},
		Note:  "CO₂ from fossil fuels and industry, not land use. International aviation and shipping count towards the world total but not any country.",
	}
	for i, c := range cs {
		m, ok := o.MethaneByISO[c.ISO]
		if !ok {
			m = math.NaN()
		}
		t.Rows = append(t.Rows, []string{
			fmt.Sprint(i + 1), c.Name, grouped(c.CO2),
			opt(c.CO2PerCapita, func(v float64) string { return fixed(v, 1, false) }),
			opt(c.Share, func(v float64) string { return fixed(v, 1, false) + "%" }),
			opt(m, grouped),
		})
	}
	return t
}

// opt formats v, or a dash where it's missing.
func opt(v float64, f func(float64) string) string {
	if math.IsNaN(v) {
		return "–"
	}
	return f(v)
}

// airPart is atmosphere's page: temperature, CO₂ and methane in the air,
// and the world's emissions.
func airPart(d *datasets) part {
	p := part{ID: "air", Title: "Air", Lede: "Global temperature, carbon dioxide and methane, from NASA, NOAA and Our World in Data, as on the atmosphere page."}
	if t := d.Temp; t != nil {
		p.Stats = append(p.Stats, tempStats(t)...)
		p.add("Temperature", seriesChart("Global surface temperature", "°C above or below the 1951–1980 mean, monthly and yearly (NASA GISTEMP v4)", "s-temp", t.Monthly, t.Annual, degC, true))
	}
	if g := d.CO2; g != nil {
		p.Stats = append(p.Stats, gasStat("CO₂ at Mauna Loa", g, 2, "ppm"))
		p.add("Greenhouse gases", gasChart("Carbon dioxide at Mauna Loa, Hawaii", "parts per million, monthly mean and with the seasonal cycle removed (NOAA GML)", g, "s-co2", "ppm", "deseasonalized"))
	}
	if g := d.CH4; g != nil {
		p.Stats = append(p.Stats, gasStat("CH₄, global mean", g, 1, "ppb"))
		p.add("Greenhouse gases", gasChart("Methane, global marine surface mean", "parts per billion, monthly mean and trend (NOAA GML)", g, "s-ch4", "ppb", "trend"))
	}
	if o := d.OWID; o != nil {
		p.Stats = append(p.Stats, owidStats(o)...)
		p.add("Emissions", emissionsChart(o))
		p.Tables = append(p.Tables, emitters(o))
	}
	return p
}
