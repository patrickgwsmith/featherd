package main

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

// datasets is everything the page draws, one field per source. A nil
// field is a source with no copy yet.
type datasets struct {
	Temp *tempData
	CO2  *gasData
	CH4  *gasData
	OWID *owidData
}

type monthly struct {
	Year, Month int
	Value       float64
}

type annual struct {
	Year  int
	Value float64
}

// tempData is GISTEMP's global anomalies in °C against 1951–1980.
type tempData struct {
	Monthly []monthly
	Annual  []annual // January–December means, complete years only
}

// gasData is a NOAA monthly series: the monthly mean, and the seasonal
// cycle removed (NOAA's "deseasonalized" for CO₂, "trend" for CH₄).
type gasData struct {
	Monthly []monthly
	Trend   []monthly
}

// owidData is the part of OWID's file the page uses. CO₂ is fossil fuels
// and industry, in million tonnes; methane is in million tonnes of CO₂
// equivalent.
type owidData struct {
	CO2, Methane []annual // the World row, by year
	// Countries are every country's rows in Year (the newest year with a
	// world CO₂ total) and MethaneYear (the newest with a world methane
	// total, which lags).
	Year, MethaneYear int
	Countries         []countryYear
	MethaneByISO      map[string]float64
}

type countryYear struct {
	Name, ISO                string
	CO2, CO2PerCapita, Share float64 // NaN where missing
}

// minRows is how many values a file needs to be taken as the real thing
// rather than an error page or a truncated download. Each has well over
// a hundred years or months.
const minRows = 100

// parseGISTEMP reads GLB.Ts+dSST.csv: a title line, then a header
// "Year,Jan,…,Dec,J-D,…", with "***" for values not in yet.
func parseGISTEMP(b []byte) (*tempData, error) {
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	h := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "Year,") {
			h = i
			break
		}
	}
	if h < 0 {
		return nil, errors.New(`no "Year," header`)
	}
	cols := map[string]int{}
	for i, c := range strings.Split(lines[h], ",") {
		cols[strings.TrimSpace(c)] = i
	}
	months := []string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}
	for _, c := range append(months, "J-D") {
		if _, ok := cols[c]; !ok {
			return nil, fmt.Errorf("no %q column", c)
		}
	}
	d := &tempData{}
	for _, l := range lines[h+1:] {
		f := strings.Split(l, ",")
		year, err := strconv.Atoi(strings.TrimSpace(f[0]))
		if err != nil || len(f) < len(cols) {
			continue // a blank line, or the header repeated
		}
		for m, c := range months {
			if v, ok := number(f[cols[c]]); ok {
				d.Monthly = append(d.Monthly, monthly{year, m + 1, v})
			}
		}
		if v, ok := number(f[cols["J-D"]]); ok {
			d.Annual = append(d.Annual, annual{year, v})
		}
	}
	if len(d.Annual) < minRows {
		return nil, fmt.Errorf("only %d annual means", len(d.Annual))
	}
	return d, nil
}

// parseNOAA reads one of GML's monthly CSVs: "#" comment lines, then a
// header naming year, month, average and the trend column. Missing months
// are negative (-99.99); no real concentration is.
func parseNOAA(b []byte, trendCol string) (*gasData, error) {
	var rows []string
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			rows = append(rows, l)
		}
	}
	if len(rows) == 0 {
		return nil, errors.New("no header")
	}
	cols := map[string]int{}
	for i, c := range strings.Split(rows[0], ",") {
		cols[strings.TrimSpace(c)] = i
	}
	for _, c := range []string{"year", "month", "average", trendCol} {
		if _, ok := cols[c]; !ok {
			return nil, fmt.Errorf("no %q column", c)
		}
	}
	d := &gasData{}
	for _, r := range rows[1:] {
		f := strings.Split(r, ",")
		if len(f) < len(cols) {
			continue
		}
		year, err1 := strconv.Atoi(strings.TrimSpace(f[cols["year"]]))
		month, err2 := strconv.Atoi(strings.TrimSpace(f[cols["month"]]))
		if err1 != nil || err2 != nil || month < 1 || month > 12 {
			continue
		}
		if v, ok := number(f[cols["average"]]); ok && v > 0 {
			d.Monthly = append(d.Monthly, monthly{year, month, v})
		}
		if v, ok := number(f[cols[trendCol]]); ok && v > 0 {
			d.Trend = append(d.Trend, monthly{year, month, v})
		}
	}
	if len(d.Monthly) < minRows {
		return nil, fmt.Errorf("only %d monthly means", len(d.Monthly))
	}
	return d, nil
}

// parseOWID reads owid-co2-data.csv, one row per country or region and
// year. Countries have an ISO code; regions and income groups don't.
func parseOWID(b []byte) (*owidData, error) {
	r := csv.NewReader(bytes.NewReader(b))
	r.ReuseRecord = true
	header, err := r.Read()
	if err != nil {
		return nil, fmt.Errorf("header: %v", err)
	}
	cols := map[string]int{}
	for i, c := range header {
		cols[c] = i
	}
	need := []string{"country", "year", "iso_code", "co2", "co2_per_capita", "share_global_co2", "methane"}
	for _, c := range need {
		if _, ok := cols[c]; !ok {
			return nil, fmt.Errorf("no %q column", c)
		}
	}
	type row struct {
		year                           int
		name, iso                      string
		co2, perCapita, share, methane float64
	}
	var countries []row
	d := &owidData{MethaneByISO: map[string]float64{}}
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		year, err := strconv.Atoi(rec[cols["year"]])
		if err != nil {
			continue
		}
		get := func(c string) float64 {
			if v, ok := number(rec[cols[c]]); ok {
				return v
			}
			return math.NaN()
		}
		name, iso := rec[cols["country"]], rec[cols["iso_code"]]
		switch {
		case name == "World":
			if v := get("co2"); !math.IsNaN(v) {
				d.CO2 = append(d.CO2, annual{year, v})
			}
			if v := get("methane"); !math.IsNaN(v) {
				d.Methane = append(d.Methane, annual{year, v})
			}
		case iso != "":
			countries = append(countries, row{year, name, iso, get("co2"), get("co2_per_capita"), get("share_global_co2"), get("methane")})
		}
	}
	if len(d.CO2) < minRows {
		return nil, fmt.Errorf("only %d years of world CO₂", len(d.CO2))
	}
	d.Year = d.CO2[len(d.CO2)-1].Year
	if len(d.Methane) > 0 {
		d.MethaneYear = d.Methane[len(d.Methane)-1].Year
	}
	for _, c := range countries {
		if c.year == d.Year {
			d.Countries = append(d.Countries, countryYear{c.name, c.iso, c.co2, c.perCapita, c.share})
		}
		if c.year == d.MethaneYear && !math.IsNaN(c.methane) {
			d.MethaneByISO[c.iso] = c.methane
		}
	}
	return d, nil
}

// number parses a CSV value such as "-.19" or "426.69"; blanks and "***"
// aren't numbers.
func number(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" || s == "***" || s == "NaN" {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}
