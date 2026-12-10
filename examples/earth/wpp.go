package main

import (
	"bytes"
	"compress/gzip"
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

// wppLastEstimate is the last year World Population Prospects 2024
// estimates; its later years are the UN's medium projection.
const wppLastEstimate = 2023

// popData is the part of the UN's file the page uses: the world, its six
// geographic regions and every country, by year from 1950 to 2100.
type popData struct {
	World     []popYear
	Regions   []popSeries
	Countries []popSeries
}

type popSeries struct {
	Name, ISO string // ISO is ISO 3166 alpha-3, for countries
	Years     []popYear
}

// popYear is one place's year. Counts are in thousands, rates per 1,000
// people a year; NaN where the file has none.
type popYear struct {
	Year                int
	Pop, Births, Deaths float64 // thousands; Pop on 1 July
	CBR, CDR, Growth    float64 // births and deaths per 1,000; growth in % a year
	TFR, LEx, MedianAge float64 // children per woman; life expectancy at birth and median age, years
}

// The geographic regions the page draws, by the UN's LocID: the Americas
// (5505) are left out, as Latin America and Northern America are in.
var wppRegions = map[string]int{
	"903": 0, // Africa
	"935": 1, // Asia
	"908": 2, // Europe
	"904": 3, // Latin America and the Caribbean
	"905": 4, // Northern America
	"909": 5, // Oceania
}

// year returns s's row for y, if it has one.
func (s popSeries) year(y int) (popYear, bool) {
	for _, p := range s.Years {
		if p.Year == y {
			return p, true
		}
	}
	return popYear{}, false
}

// parseWPP reads WPP2024_Demographic_Indicators_Medium.csv.gz: gzipped
// CSV with a byte order mark, one row per location and year, with LocID,
// ISO3_code, LocTypeName ("World", "Geographic region", "Country/Area",
// and groupings the page doesn't use), Location (quoted where it has a
// comma), Time and an indicator per column.
func parseWPP(b []byte) (*popData, error) {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("not gzip: %v", err)
	}
	r := csv.NewReader(zr)
	r.ReuseRecord = true
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil {
		return nil, fmt.Errorf("header: %v", err)
	}
	cols := map[string]int{}
	for i, c := range header {
		cols[strings.TrimPrefix(c, "\ufeff")] = i
	}
	need := []string{"LocID", "ISO3_code", "LocTypeName", "Location", "Time",
		"TPopulation1July", "Births", "Deaths", "CBR", "CDR", "PopGrowthRate", "TFR", "LEx", "MedianAgePop"}
	width := 0
	for _, c := range need {
		i, ok := cols[c]
		if !ok {
			return nil, fmt.Errorf("no %q column", c)
		}
		width = max(width, i+1)
	}
	d := &popData{Regions: make([]popSeries, len(wppRegions))}
	byISO := map[string]int{}
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(rec) < width {
			continue
		}
		year, err := strconv.Atoi(rec[cols["Time"]])
		if err != nil {
			continue
		}
		get := func(c string) float64 {
			if v, ok := number(rec[cols[c]]); ok {
				return v
			}
			return math.NaN()
		}
		p := popYear{year, get("TPopulation1July"), get("Births"), get("Deaths"),
			get("CBR"), get("CDR"), get("PopGrowthRate"), get("TFR"), get("LEx"), get("MedianAgePop")}
		if math.IsNaN(p.Pop) {
			continue // 2101, which has only the population on 1 January
		}
		switch rec[cols["LocTypeName"]] {
		case "World":
			d.World = append(d.World, p)
		case "Geographic region":
			if i, ok := wppRegions[rec[cols["LocID"]]]; ok {
				d.Regions[i].Name = rec[cols["Location"]]
				d.Regions[i].Years = append(d.Regions[i].Years, p)
			}
		case "Country/Area":
			iso := rec[cols["ISO3_code"]]
			if iso == "" {
				continue
			}
			i, ok := byISO[iso]
			if !ok {
				i = len(d.Countries)
				byISO[iso] = i
				d.Countries = append(d.Countries, popSeries{Name: rec[cols["Location"]], ISO: iso})
			}
			d.Countries[i].Years = append(d.Countries[i].Years, p)
		}
	}
	if len(d.World) < minRows {
		return nil, fmt.Errorf("only %d years for the world", len(d.World))
	}
	if len(d.Countries) < 150 {
		return nil, fmt.Errorf("only %d countries", len(d.Countries))
	}
	for _, rg := range d.Regions {
		if len(rg.Years) == 0 {
			return nil, fmt.Errorf("no rows for a geographic region")
		}
	}
	return d, nil
}
