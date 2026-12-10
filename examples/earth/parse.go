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
	"time"
)

// datasets is everything the page draws, one field per source. A nil
// field is a source with no copy yet. The parsers for atmosphere's and
// hydrosphere's files are theirs, copied.
type datasets struct {
	// From the atmosphere bucket.
	Temp *tempData
	CO2  *gasData
	CH4  *gasData
	OWID *owidData
	// From the hydrosphere bucket.
	GMSL            *lsaData
	Tide            []monthly // mm above the gauge's datum
	SST             []monthly // °C against 1961–1990
	OHC700, OHC2000 []annual  // 10²² J
	PH              []phSample
	IceN, IceS      []daily // million km²
	River           []daily // m³/s
	// Mirrored into earth's own bucket.
	Pop *popData
}

type monthly struct {
	Year, Month int
	Value       float64
}

type annual struct {
	Year  int
	Value float64
}

type daily struct {
	Date  time.Time // UTC midnight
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

// lsaData is NOAA's global mean sea level: one value per satellite cycle,
// about every ten days, in mm, with the seasonal cycle removed.
type lsaData struct {
	Points []point // decimal year, mm
	Trend  float64 // NOAA's rate, mm a year; NaN if the header doesn't give it
}

// phSample is one HOT cruise's surface water. Either value is NaN where
// the cruise didn't have it.
type phSample struct {
	Date     time.Time
	PH, PCO2 float64 // pH in situ, total scale; pCO₂ in situ, µatm
}

// lines splits a file into lines without "\r".
func lines(b []byte) []string {
	return strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
}

// decimalMonth is the month a decimal year such as 1914.4583 (mid-June)
// falls in.
func decimalMonth(x float64) (year, month int) {
	year = int(math.Floor(x))
	month = int((x-float64(year))*12) + 1
	return year, min(max(month, 1), 12)
}

// parseLSA reads NOAA LSA's slr_sla_gbl_*.csv: "#" lines, one of them
// "#trend = 3.11 mm/year", then "year,TOPEX/Poseidon,Jason-1,…" with one
// column per mission, and a row per cycle with a value under the mission
// that flew it. Where missions overlap, a row's values are averaged.
func parseLSA(b []byte) (*lsaData, error) {
	d := &lsaData{Trend: math.NaN()}
	header := false
	for _, l := range lines(b) {
		l = strings.TrimSpace(l)
		switch {
		case l == "":
		case strings.HasPrefix(l, "#"):
			if k, v, ok := strings.Cut(strings.TrimPrefix(l, "#"), "="); ok && strings.TrimSpace(k) == "trend" {
				f := strings.Fields(v)
				if len(f) > 0 {
					if t, ok := number(f[0]); ok {
						d.Trend = t
					}
				}
			}
		case strings.HasPrefix(l, "year,"):
			header = true
		case header:
			f := strings.Split(l, ",")
			x, ok := number(f[0])
			if !ok {
				continue
			}
			sum, n := 0.0, 0
			for _, s := range f[1:] {
				if v, ok := number(s); ok {
					sum, n = sum+v, n+1
				}
			}
			if n > 0 {
				d.Points = append(d.Points, point{x, sum / float64(n)})
			}
		}
	}
	if !header {
		return nil, errors.New(`no "year," header`)
	}
	if len(d.Points) < 300 {
		return nil, fmt.Errorf("only %d cycles", len(d.Points))
	}
	return d, nil
}

// parsePSMSL reads a PSMSL RLR monthly file: "1914.4583;  7022; 5;000",
// the middle of the month, mean sea level in mm above the station's
// datum, days missing, and flags. -99999 is a missing month, and a month
// with any flag set is left out.
func parsePSMSL(b []byte) ([]monthly, error) {
	var out []monthly
	for _, l := range lines(b) {
		f := strings.Split(l, ";")
		if len(f) != 4 {
			continue
		}
		x, ok1 := number(f[0])
		v, ok2 := number(f[1])
		if !ok1 || !ok2 || v == -99999 || strings.TrimSpace(f[3]) != "000" {
			continue
		}
		y, m := decimalMonth(x)
		out = append(out, monthly{y, m, v})
	}
	if len(out) < 120 {
		return nil, fmt.Errorf("only %d months", len(out))
	}
	return out, nil
}

// parseHadSST reads HadSST4's monthly global CSV: "year,month,anomaly,…".
func parseHadSST(b []byte) ([]monthly, error) {
	ls := lines(b)
	cols := map[string]int{}
	for i, c := range strings.Split(ls[0], ",") {
		cols[strings.TrimSpace(c)] = i
	}
	for _, c := range []string{"year", "month", "anomaly"} {
		if _, ok := cols[c]; !ok {
			return nil, fmt.Errorf("no %q column", c)
		}
	}
	var out []monthly
	for _, l := range ls[1:] {
		f := strings.Split(l, ",")
		if len(f) < len(cols) {
			continue
		}
		y, err1 := strconv.Atoi(strings.TrimSpace(f[cols["year"]]))
		m, err2 := strconv.Atoi(strings.TrimSpace(f[cols["month"]]))
		v, ok := number(f[cols["anomaly"]])
		if err1 != nil || err2 != nil || m < 1 || m > 12 || !ok {
			continue
		}
		out = append(out, monthly{y, m, v})
	}
	if len(out) < 1200 {
		return nil, fmt.Errorf("only %d months", len(out))
	}
	return out, nil
}

// parseOHC reads one of NCEI's yearly heat content files: a header
// "YEAR WO WOse NH …" and a row per year, "2025.500  32.533 …", the world
// ocean's anomaly in 10²² J in WO.
func parseOHC(b []byte, minYears int) ([]annual, error) {
	ls := lines(b)
	h := strings.Fields(ls[0])
	if len(h) < 2 || h[0] != "YEAR" || h[1] != "WO" {
		return nil, errors.New(`no "YEAR WO" header`)
	}
	var out []annual
	for _, l := range ls[1:] {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		x, ok1 := number(f[0])
		v, ok2 := number(f[1])
		if ok1 && ok2 {
			out = append(out, annual{int(math.Floor(x)), v})
		}
	}
	if len(out) < minYears {
		return nil, fmt.Errorf("only %d years", len(out))
	}
	return out, nil
}

// parseHOT reads HOT_surface_CO2.txt: a few lines of title and citation,
// then a tab-separated header "cruise days date temp …" and a row per
// cruise, dated like "31-Oct-88", with -999 for what wasn't measured.
func parseHOT(b []byte) ([]phSample, error) {
	ls := lines(b)
	h := -1
	cols := map[string]int{}
	for i, l := range ls {
		if strings.HasPrefix(l, "cruise\t") {
			h = i
			for j, c := range strings.Split(l, "\t") {
				cols[strings.TrimSpace(c)] = j
			}
			break
		}
	}
	if h < 0 {
		return nil, errors.New(`no "cruise" header`)
	}
	for _, c := range []string{"date", "pHcalc_insitu", "pCO2calc_insitu"} {
		if _, ok := cols[c]; !ok {
			return nil, fmt.Errorf("no %q column", c)
		}
	}
	get := func(f []string, c string) float64 {
		if v, ok := number(f[cols[c]]); ok && v != -999 {
			return v
		}
		return math.NaN()
	}
	var out []phSample
	for _, l := range ls[h+1:] {
		f := strings.Split(l, "\t")
		if len(f) <= max(cols["date"], cols["pHcalc_insitu"], cols["pCO2calc_insitu"]) {
			continue
		}
		// Go reads two-digit years as 1969–2068; HOT began in 1988.
		t, err := time.Parse("2-Jan-06", strings.TrimSpace(f[cols["date"]]))
		if err != nil {
			continue
		}
		s := phSample{t, get(f, "pHcalc_insitu"), get(f, "pCO2calc_insitu")}
		if !math.IsNaN(s.PH) || !math.IsNaN(s.PCO2) {
			out = append(out, s)
		}
	}
	if len(out) < 100 {
		return nil, fmt.Errorf("only %d cruises", len(out))
	}
	return out, nil
}

// parseNSIDC reads a Sea Ice Index daily extent file: a header "Year,
// Month, Day, Extent, Missing, Source Data", a line of units, then
// "1978,    10,  26,     10.231, …" with the source files after, which
// may hold commas of their own.
func parseNSIDC(b []byte) ([]daily, error) {
	ls := lines(b)
	h := strings.Split(ls[0], ",")
	if len(h) < 4 || strings.TrimSpace(h[0]) != "Year" || strings.TrimSpace(h[3]) != "Extent" {
		return nil, errors.New(`no "Year, Month, Day, Extent" header`)
	}
	var out []daily
	for _, l := range ls[1:] {
		f := strings.SplitN(l, ",", 5)
		if len(f) < 4 {
			continue
		}
		y, err1 := strconv.Atoi(strings.TrimSpace(f[0]))
		m, err2 := strconv.Atoi(strings.TrimSpace(f[1]))
		dd, err3 := strconv.Atoi(strings.TrimSpace(f[2]))
		v, ok := number(f[3])
		if err1 != nil || err2 != nil || err3 != nil || !ok || v < 0 {
			continue // the units line, or a missing day (-9999)
		}
		out = append(out, daily{time.Date(y, time.Month(m), dd, 0, 0, 0, 0, time.UTC), v})
	}
	if len(out) < 3000 {
		return nil, fmt.Errorf("only %d days", len(out))
	}
	return out, nil
}

// cfs is a cubic foot in m³.
const cfs = 0.028316846592

// parseUSGS reads an NWIS daily values RDB file: "#" lines, a
// tab-separated header naming "<ts>_00060_00003", the daily mean
// discharge in ft³/s, a line of column formats, then a row per day. A
// value can be a word such as "Ice" instead of a number; those days are
// left out. Values are converted to m³/s.
func parseUSGS(b []byte) ([]daily, error) {
	var rows []string
	for _, l := range lines(b) {
		if l != "" && !strings.HasPrefix(l, "#") {
			rows = append(rows, l)
		}
	}
	if len(rows) < 2 {
		return nil, errors.New("no header")
	}
	date, val := -1, -1
	for i, c := range strings.Split(rows[0], "\t") {
		switch {
		case c == "datetime":
			date = i
		case strings.HasSuffix(c, "_00060_00003") && val < 0:
			val = i
		}
	}
	if date < 0 || val < 0 {
		return nil, errors.New(`no "datetime" and discharge columns`)
	}
	var out []daily
	for _, r := range rows[2:] {
		f := strings.Split(r, "\t")
		if len(f) <= max(date, val) {
			continue
		}
		t, err := time.Parse("2006-01-02", f[date])
		v, ok := number(f[val])
		if err != nil || !ok || v < 0 {
			continue
		}
		out = append(out, daily{t, v * cfs})
	}
	if len(out) < 3000 {
		return nil, fmt.Errorf("only %d days", len(out))
	}
	return out, nil
}

// number parses a value such as "-.19" or "7022"; blanks and "NaN" aren't
// numbers.
func number(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" || s == "NaN" {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}
