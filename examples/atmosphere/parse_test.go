package main

import (
	"math"
	"reflect"
	"strings"
	"testing"
)

func TestParseGISTEMP(t *testing.T) {
	d, err := parseGISTEMP([]byte(strings.ReplaceAll(gistempCSV(1.19), "\n", "\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(d.Annual); n != 146 || d.Annual[n-1] != (annual{2025, 1.19}) {
		t.Errorf("annual: %d, last %v", n, d.Annual[n-1])
	}
	// 2026 has ten months and no J-D yet.
	if last := d.Monthly[len(d.Monthly)-1]; last != (monthly{2026, 10, 1.55}) {
		t.Errorf("last month %v", last)
	}
	if first := d.Monthly[0]; first != (monthly{1880, 1, -0.7}) {
		t.Errorf("first month %v", first)
	}

	for name, body := range map[string]string{
		"html":      "<html>Service Unavailable</html>",
		"no J-D":    "Year,Jan,Feb,Mar,Apr,May,Jun,Jul,Aug,Sep,Oct,Nov,Dec\n1880,.1,.1,.1,.1,.1,.1,.1,.1,.1,.1,.1,.1\n",
		"truncated": gistempCSV(1)[:2000],
	} {
		if _, err := parseGISTEMP([]byte(body)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestParseNOAA(t *testing.T) {
	d, err := parseNOAA([]byte(noaaCSV("trend", 1640)), "trend")
	if err != nil {
		t.Fatal(err)
	}
	// One month a year for 44 years, less November and December 2026, and
	// June 1990's -99.99 average left out.
	if len(d.Monthly) != 44*12-2-1 || len(d.Trend) != 44*12-2 {
		t.Errorf("%d months, %d trend", len(d.Monthly), len(d.Trend))
	}
	for _, m := range d.Monthly {
		if m.Value < 0 {
			t.Fatalf("missing value kept: %v", m)
		}
	}
	if _, err := parseNOAA([]byte(noaaCSV("trend", 1640)), "deseasonalized"); err == nil {
		t.Error("parsed without its trend column")
	}
	if _, err := parseNOAA([]byte("# only comments\n"), "trend"); err == nil {
		t.Error("parsed only comments")
	}
}

func TestParseOWID(t *testing.T) {
	d, err := parseOWID([]byte(owidCSV()))
	if err != nil {
		t.Fatal(err)
	}
	if d.Year != 2025 || d.MethaneYear != 2024 || len(d.CO2) != 176 || len(d.Methane) != 175 {
		t.Errorf("years %d, %d; %d CO₂, %d methane", d.Year, d.MethaneYear, len(d.CO2), len(d.Methane))
	}
	var names []string
	for _, c := range d.Countries {
		names = append(names, c.Name)
	}
	// Asia has no ISO code: regions aren't countries.
	if want := []string{"Atlantis", "Big <b>Land</b>, Rep.", "Nowhere"}; !reflect.DeepEqual(names, want) {
		t.Errorf("countries %q", names)
	}
	if !math.IsNaN(d.Countries[2].CO2) {
		t.Error("a blank CO₂ isn't NaN")
	}
	if want := map[string]float64{"ATL": 7, "BIG": 1234.5}; !reflect.DeepEqual(d.MethaneByISO, want) {
		t.Errorf("methane %v", d.MethaneByISO)
	}
	if _, err := parseOWID([]byte("country,year,co2\nWorld,2020,1\n")); err == nil {
		t.Error("parsed without its columns")
	}
	if _, err := parseOWID([]byte(`country,year,iso_code,co2,co2_per_capita,methane,share_global_co2` + "\n\"unterminated")); err == nil {
		t.Error("parsed broken CSV")
	}
}

func TestTicks(t *testing.T) {
	for _, c := range []struct {
		lo, hi float64
		n      int
		want   []float64
	}{
		{-0.81, 1.55, 5, []float64{-1, -0.5, 0, 0.5, 1, 1.5, 2}},
		{313.2, 431.6, 5, []float64{300, 325, 350, 375, 400, 425, 450}},
		{1880, 2027, 8, []float64{1880, 1900, 1920, 1940, 1960, 1980, 2000, 2020, 2040}},
		{0, 39000, 5, []float64{0, 10000, 20000, 30000, 40000}},
		{5, 5, 5, []float64{5, 6}},
	} {
		if got := ticks(c.lo, c.hi, c.n); !reflect.DeepEqual(got, c.want) {
			t.Errorf("ticks(%v, %v) = %v, want %v", c.lo, c.hi, got, c.want)
		}
	}
}

func TestFormat(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{fixed(1.19, 2, true), "+1.19"},
		{fixed(-0.2, 1, true), "−0.2"},
		{fixed(-0.001, 2, true), "0.00"},
		{fixed(0, 1, true), "0.0"},
		{fixed(426.694, 2, false), "426.69"},
		{grouped(12416.7), "12 417"},
		{grouped(460), "460"},
		{grouped(-1234), "−1 234"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

func TestChartEscapesAndHandlesNoData(t *testing.T) {
	c := chart{Title: `<script>`, Caption: "a & b", Format: func(v float64) string { return fixed(v, 0, false) },
		Lines: []line{{Label: `"x"<y>`, Class: "s-co2", Points: []point{{2000.5, 1}, {2001.5, 2}}}},
		Bands: []band{{2000, 2001, "<b>2000</b>"}}}
	h := string(c.HTML())
	for _, bad := range []string{"<script>", "<b>", `"x"<y>`} {
		if strings.Contains(h, bad) {
			t.Errorf("unescaped %q", bad)
		}
	}
	if !strings.Contains(h, "<polyline") || !strings.Contains(h, "&lt;b&gt;2000&lt;/b&gt;") {
		t.Error("chart not drawn")
	}
	empty := string(chart{Title: "t", Format: func(float64) string { return "" }}.HTML())
	if !strings.Contains(empty, "No data yet.") || strings.Contains(empty, "<svg") {
		t.Error("an empty chart drew an SVG")
	}
}
