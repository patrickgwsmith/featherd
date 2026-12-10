package main

import (
	"math"
	"strings"
	"testing"
)

func TestParseWPP(t *testing.T) {
	d, err := parseWPP([]byte(wppGz(8300000)))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(d.World); n != 151 || d.World[0].Year != 1950 || d.World[n-1].Year != 2100 {
		t.Errorf("world: %d years, %d to %d; want 1950 to 2100 without 2101", n, d.World[0].Year, d.World[n-1].Year)
	}
	if len(d.Regions) != 6 || d.Regions[0].Name != "Region 903" || d.Regions[5].Name != "Region 909" {
		t.Errorf("regions: %d, %q … %q", len(d.Regions), d.Regions[0].Name, d.Regions[len(d.Regions)-1].Name)
	}
	if len(d.Countries) != 161 {
		t.Errorf("%d countries; want 161, without the one with no ISO code", len(d.Countries))
	}
	var big popSeries
	for _, c := range d.Countries {
		if c.ISO == "BIG" {
			big = c
		}
	}
	y, ok := big.year(2026)
	if big.Name != "Big <b>Land</b>, Rep." || !ok || y.Pop != 1500000 || y.TFR != 1.03 || y.Growth != -0.21 {
		t.Errorf("quoted country: %q %+v", big.Name, y)
	}
	for name, body := range map[string]string{
		"not gzip":  wppCSV(8300000),
		"html":      "<html>Service Unavailable</html>",
		"truncated": wppGz(8300000)[:20000],
		"no column": gz(strings.Replace(wppCSV(8300000), ",TFR,", ",TFR2,", 1)),
	} {
		if _, err := parseWPP([]byte(body)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestFitYears(t *testing.T) {
	var xs, ys []annual
	for y := 2000; y < 2020; y++ {
		xs = append(xs, annual{y, float64(y - 2000)})
		ys = append(ys, annual{y + 5, 0}) // only 15 years overlap
	}
	for i := range ys {
		ys[i].Value = 3 - 2*float64(ys[i].Year-2000)
	}
	f, ok := fitYears(xs, ys)
	if !ok || math.Abs(f.slope+2) > 1e-9 || math.Abs(f.intercept-3) > 1e-9 || math.Abs(f.r+1) > 1e-9 || f.from != 2005 || f.to != 2019 || f.n != 15 {
		t.Errorf("fit: %+v %v", f, ok)
	}
	if _, ok := fitYears(xs[:5], ys); ok {
		t.Error("fitted fewer than ten years")
	}
}

func TestScatterChart(t *testing.T) {
	xs := []annual{{2000, 0.1}, {2001, 0.5}, {2002, 0.3}}
	ys := []annual{{2000, 12}, {2001, 10}, {2002, 11}}
	c := scatter("<t>", "c", "s-arctic", xs, ys, "x <axis>",
		func(v float64) string { return fixed(v, 1, true) }, func(v float64) string { return fixed(v, 0, false) },
		func(y int, x, v float64) string { return "<b>tip</b>" })
	h := string(c.HTML())
	if strings.Count(h, "<circle") != 3 || !strings.Contains(h, "&lt;b&gt;tip&lt;/b&gt;") || !strings.Contains(h, "x &lt;axis&gt;") {
		t.Errorf("scatter: %s", h)
	}
	if strings.Contains(h, "<b>") || strings.Contains(h, "<t>") {
		t.Error("unescaped text")
	}
	if !strings.Contains(h, ">+0.2<") {
		t.Error("x axis not formatted with XFormat")
	}
}

func TestPopChartSplitsProjections(t *testing.T) {
	ys := []popYear{{Year: 2022, Pop: 1}, {Year: 2023, Pop: 2}, {Year: 2024, Pop: 3}, {Year: 2025, Pop: math.NaN()}}
	c := popChart("t", "c", billion, 1, true, []popLine{{"W", "s-world", ys, func(y popYear) float64 { return y.Pop }}})
	est, proj := c.Lines[0], c.Lines[1]
	if len(est.Points) != 2 || len(proj.Points) != 2 || !proj.Dashed || est.Dashed || proj.Label != "" {
		t.Fatalf("lines: %+v", c.Lines)
	}
	if est.Label != "W, 2023: 2.00 billion; 2024: 3.00 billion" {
		t.Errorf("label %q", est.Label)
	}
	h := string(c.HTML())
	if strings.Count(h, `class="s-world proj"`) != 1 || strings.Count(h, "<li ") != 1 || !strings.Contains(h, "2024, projected") {
		t.Errorf("chart: %s", h)
	}
}

func TestSourceKeysMatchTheirExamples(t *testing.T) {
	// The keys atmosphere and hydrosphere store their files under.
	for name, key := range map[string]string{
		"owid-co2":         "refs/raw.githubusercontent.com/owid/co2-data/master/owid-co2-data.csv",
		"nsidc-south":      "refs/noaadata.apps.nsidc.org/NOAA/G02135/south/daily/data/S_seaice_extent_daily_v4.0.csv",
		"usgs-mississippi": "refs/waterservices.usgs.gov/nwis/dv/07010000-00060-00003.rdb",
	} {
		if got := sourceOf(name).refKey(); got != key {
			t.Errorf("%s: %s, want %s", name, got, key)
		}
	}
	seen := map[string]bool{}
	for _, s := range defaultSources {
		if seen[s.Name] {
			t.Errorf("%s twice", s.Name)
		}
		seen[s.Name] = true
		if s.Example != "" && s.Example != "atmosphere" && s.Example != "hydrosphere" {
			t.Errorf("%s: example %q", s.Name, s.Example)
		}
	}
}
