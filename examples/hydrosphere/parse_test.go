package main

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestParseLSA(t *testing.T) {
	d, err := parseLSA([]byte(strings.ReplaceAll(lsaCSV(101), "\n", "\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	if d.Trend != 3.11 {
		t.Errorf("trend %v", d.Trend)
	}
	// 2002's rows have TOPEX and Jason-1, a millimetre either side.
	for _, p := range d.Points {
		if int(p.X) == 2002 && math.Abs(p.Y-(p.X-1993)*3) > 0.01 {
			t.Fatalf("overlapping missions not averaged: %v", p)
		}
	}
	if _, err := parseLSA([]byte(strings.Replace(lsaCSV(101), "#trend", "#slope", 1))); err != nil {
		t.Errorf("no trend line: %v", err)
	}
	for name, body := range map[string]string{
		"html":      "<html>Service Unavailable</html>",
		"truncated": lsaCSV(101)[:4000],
	} {
		if _, err := parseLSA([]byte(body)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestParsePSMSL(t *testing.T) {
	ms, err := parsePSMSL([]byte(psmslData()))
	if err != nil {
		t.Fatal(err)
	}
	if ms[0] != (monthly{1914, 6, 7000}) || ms[len(ms)-1] != (monthly{2025, 1, 7111}) {
		t.Errorf("first %v, last %v", ms[0], ms[len(ms)-1])
	}
	for _, m := range ms {
		if m.Year == 1950 && m.Month == 3 || m.Year == 1960 && m.Month == 4 {
			t.Errorf("missing or flagged month kept: %v", m)
		}
	}
	if _, err := parsePSMSL([]byte("<html>404</html>")); err == nil {
		t.Error("parsed an error page")
	}
}

func TestParseHadSST(t *testing.T) {
	ms, err := parseHadSST([]byte(hadsstCSV(0.84)))
	if err != nil {
		t.Fatal(err)
	}
	if last := ms[len(ms)-1]; last != (monthly{2026, 10, 1.21}) {
		t.Errorf("last %v", last)
	}
	if _, err := parseHadSST([]byte("year,month,value\n1850,1,0.1\n")); err == nil {
		t.Error("parsed without an anomaly column")
	}
}

func TestParseOHC(t *testing.T) {
	as, err := parseOHC([]byte(ohcDat(2005, 32.533)), 15)
	if err != nil {
		t.Fatal(err)
	}
	if as[0].Year != 2005 || as[len(as)-1] != (annual{2025, 32.533}) {
		t.Errorf("first %v, last %v", as[0], as[len(as)-1])
	}
	if _, err := parseOHC([]byte(ohcDat(2005, 32.533)), 50); err == nil {
		t.Error("21 years passed a minimum of 50")
	}
	if _, err := parseOHC([]byte("<html>\n2025.500 1 2\n"), 1); err == nil {
		t.Error("parsed without a header")
	}
}

func TestParseHOT(t *testing.T) {
	ps, err := parseHOT([]byte(hotTxt()))
	if err != nil {
		t.Fatal(err)
	}
	// One cruise a month from November 1988 to December 2024, less the
	// one with neither value.
	if len(ps) != 2+36*12-1 {
		t.Errorf("%d cruises", len(ps))
	}
	if first := ps[0]; !first.Date.Equal(time.Date(1988, 11, 15, 0, 0, 0, 0, time.UTC)) || first.PH != 8.1083 {
		t.Errorf("first %+v", first)
	}
	if last := ps[len(ps)-1]; last.Date.Year() != 2024 {
		t.Errorf("two-digit year read as %d", last.Date.Year())
	}
	if _, err := parseHOT([]byte(strings.Replace(hotTxt(), "pHcalc_insitu", "pH", 1))); err == nil {
		t.Error("parsed without its pH column")
	}
}

func TestParseNSIDC(t *testing.T) {
	ds, err := parseNSIDC([]byte(nsidcCSV(10.11)))
	if err != nil {
		t.Fatal(err)
	}
	if first := ds[0]; !first.Date.Equal(time.Date(1978, 10, 26, 0, 0, 0, 0, time.UTC)) || first.Value != 12 {
		t.Errorf("first %+v", first)
	}
	if last := ds[len(ds)-1]; last.Value != 10.11 {
		t.Errorf("last %+v", last)
	}
	// Complete years only: not 1978, nor 1988 with most of January
	// missing, nor 2026, still under way; 1979–1986 have every other day.
	var years []int
	for _, a := range annualOfDaily(ds) {
		years = append(years, a.Year)
	}
	if years[0] != 1979 || years[len(years)-1] != 2025 || len(years) != 2025-1979 {
		t.Errorf("complete years %v", years)
	}
	for _, y := range years {
		if y == 1988 {
			t.Error("1988 counted as complete")
		}
	}
	if _, err := parseNSIDC([]byte("Year, Month, Day, Area\n")); err == nil {
		t.Error("parsed without an Extent column")
	}
}

func TestParseUSGS(t *testing.T) {
	ds, err := parseUSGS([]byte(usgsRDB("00:45:12", 134000)))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if d.Date.Equal(time.Date(2001, 1, 9, 0, 0, 0, 0, time.UTC)) {
			t.Error(`an "Ice" day kept`)
		}
	}
	if v := ds[0].Value; math.Abs(v-2831.6846592) > 1e-6 {
		t.Errorf("100 000 ft³/s is %v m³/s", v)
	}
	if _, err := parseUSGS([]byte("# No sites found matching all criteria\n")); err == nil {
		t.Error("parsed only comments")
	}
}

func TestVolatileLines(t *testing.T) {
	var usgs source
	for _, s := range defaultSources {
		if s.Name == "usgs-mississippi" {
			usgs = s
		}
	}
	a, b := usgs.content([]byte(usgsRDB("00:45:12", 1))), usgs.content([]byte(usgsRDB("03:00:00", 1)))
	if a == "" || a != b {
		t.Error("a new retrieval time changed the content")
	}
	if a == usgs.content([]byte(usgsRDB("00:45:12", 2))) {
		t.Error("a new value didn't change the content")
	}
	if (source{}).content([]byte("x")) != "" {
		t.Error("a source without volatile lines has a content hash")
	}
}

func TestSameDay(t *testing.T) {
	var ds []daily
	for y := 2000; y <= 2003; y++ {
		ds = append(ds, daily{time.Date(y, 2, 28, 0, 0, 0, 0, time.UTC), float64(y - 2000)})
	}
	// 29 February looks at the 28th; the median of 0, 1, 2, 3 is 1.5.
	if v, _ := sameDay(ds, time.Date(2004, 2, 29, 0, 0, 0, 0, time.UTC), 2000, 2003, true); v != 1.5 {
		t.Errorf("median %v", v)
	}
	if v, _ := sameDay(ds, time.Date(2004, 3, 2, 0, 0, 0, 0, time.UTC), 2000, 2001, false); v != 0.5 {
		t.Errorf("mean %v", v)
	}
	if v, _ := sameDay(ds, time.Date(2004, 6, 1, 0, 0, 0, 0, time.UTC), 2000, 2003, false); !math.IsNaN(v) {
		t.Errorf("no days, but %v", v)
	}
}
