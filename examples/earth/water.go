package main

import (
	"fmt"
	"math"
)

// waterPart is hydrosphere's page: sea level, ocean temperature, heat and
// pH, sea ice and the Mississippi.
func waterPart(d *datasets) part {
	p := part{ID: "water", Title: "Water", Lede: "Sea level, ocean heat and acidity, sea ice and a great river, from NOAA, PSMSL, the Met Office, the Hawaii Ocean Time-series, NSIDC and USGS, as on the hydrosphere page."}
	if g := d.GMSL; g != nil {
		ms := monthlyOfPoints(g.Points)
		as := annualOf(ms, 10)
		if s, ok := riseStat("Global sea level", as, mm); ok {
			if !math.IsNaN(g.Trend) {
				s.Note += fmt.Sprintf("; NOAA's trend %s mm a year", fixed(g.Trend, 2, false))
			}
			p.Stats = append(p.Stats, s)
		}
		p.add("Sea level", seriesChart("Global mean sea level", "mm, from satellite altimetry, seasonal cycle removed, averaged by month; the zero is arbitrary (NOAA LSA)", "s-sea", ms, as, mm, false))
	}
	if t := d.Tide; t != nil {
		base := baseline(annualOf(t, 10), 1961, 1990)
		ms := make([]monthly, len(t))
		for i, m := range t {
			ms[i] = monthly{m.Year, m.Month, m.Value - base}
		}
		as := annualOf(ms, 10)
		if s, ok := trendStat("Sea level at Sydney", as, 30, mm); ok {
			p.Stats = append(p.Stats, s)
		}
		p.add("Sea level", seriesChart("Sea level at Fort Denison, Sydney", "mm against 1961–1990, from the tide gauge, monthly and yearly; the land moves too (PSMSL)", "s-tide", ms, as, mm, true))
	}
	if s := d.SST; s != nil {
		as := annualOf(s, 12)
		p.Stats = append(p.Stats, anomalyStats("Sea surface", s, as, degC, "vs 1961–1990")...)
		p.add("Ocean temperature and heat", seriesChart("Global sea surface temperature", "°C above or below the 1961–1990 mean, monthly and yearly (Met Office HadSST4)", "s-sst", s, as, degC, true))
	}
	if d.OHC700 != nil || d.OHC2000 != nil {
		if s, ok := ohcStat(d.OHC2000, "0–2000 m"); ok {
			p.Stats = append(p.Stats, s)
		} else if s, ok := ohcStat(d.OHC700, "0–700 m"); ok {
			p.Stats = append(p.Stats, s)
		}
		p.add("Ocean temperature and heat", ohcChart(d.OHC700, d.OHC2000))
	}
	if ps := d.PH; ps != nil {
		phs, pco2 := hotPoints(ps)
		if n := len(phs); n > 1 {
			p.Stats = append(p.Stats, stat{"Ocean pH at Station ALOHA, " + monthOfX(phs[n-1].X), fixed(phs[n-1].Y, 3, false),
				fmt.Sprintf("%s a decade since %d; lower is more acidic", fixed(slope(phs)*10, 3, true), int(phs[0].X))})
		}
		if n := len(pco2); n > 1 {
			p.Stats = append(p.Stats, stat{"Seawater CO₂ at ALOHA, " + monthOfX(pco2[n-1].X), fixed(pco2[n-1].Y, 0, false) + " µatm",
				fmt.Sprintf("%s µatm a year since %d, as the air's rises", fixed(slope(pco2), 2, true), int(pco2[0].X))})
		}
		ms := monthlyOfPoints(phs)
		p.add("Acidity", seriesChart("Surface ocean pH at Station ALOHA, north of Oʻahu", "pH in situ, total scale, each cruise and the yearly mean; a fall of 0.1 is about 26% more hydrogen ions (Hawaii Ocean Time-series)", "s-ph", ms, annualOf(ms, 5), pH, false))
	}
	for _, ice := range []struct {
		name, class string
		ds          []daily
	}{{"Arctic", "s-arctic", d.IceN}, {"Antarctic", "s-antarctic", d.IceS}} {
		if ice.ds == nil {
			continue
		}
		p.Stats = append(p.Stats, iceStat(ice.name, ice.ds))
		ms := monthlyOfDaily(ice.ds)
		c := seriesChart(ice.name+" sea ice extent", "million km² with at least 15% ice, monthly and yearly means (NSIDC Sea Ice Index)", ice.class, ms, annualOfDaily(ice.ds), mkm2, false)
		c.FromZero = true
		p.add("Sea ice", c)
	}
	if r := d.River; r != nil {
		p.Stats = append(p.Stats, riverStat(r))
		ms := monthlyOfDaily(r)
		c := seriesChart("The Mississippi at St. Louis", "m³/s, monthly and yearly mean flow (USGS)", "s-river", ms, annualOfDaily(r), m3s, false)
		c.FromZero = true
		p.add("Rivers", c)
	}
	return p
}

// hotPoints splits HOT's cruises into pH and pCO₂, each by decimal year.
func hotPoints(ps []phSample) (phs, pco2 []point) {
	for _, s := range ps {
		x := dayX(s.Date)
		if !math.IsNaN(s.PH) {
			phs = append(phs, point{x, s.PH})
		}
		if !math.IsNaN(s.PCO2) {
			pco2 = append(pco2, point{x, s.PCO2})
		}
	}
	return phs, pco2
}
