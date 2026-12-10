package main

import (
	"fmt"
	"math"
	"sort"
	"time"
)

var monthNames = [...]string{"", "Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}

func monthName(m monthly) string { return fmt.Sprintf("%s %d", monthNames[m.Month], m.Year) }
func dayName(t time.Time) string { return t.Format("2 Jan 2006") }

// stat is one headline number.
type stat struct {
	Label, Value, Note string
}

// unit formats a series' values: digits after the point, and a sign for
// anomalies.
type unit struct {
	Name    string
	Digits  int
	Signed  bool
	Grouped bool // whole numbers with thin spaces between thousands
}

func (u unit) num(v float64) string {
	if u.Grouped {
		return grouped(v)
	}
	return fixed(v, u.Digits, u.Signed)
}
func (u unit) fmt(v float64) string {
	if u.Name == "" {
		return u.num(v)
	}
	return u.num(v) + " " + u.Name
}

var (
	mm   = unit{"mm", 0, true, false}
	degC = unit{"°C", 2, true, false}
	pH   = unit{"", 3, false, false}
	mkm2 = unit{"M km²", 2, false, false}
	m3s  = unit{"m³/s", 0, false, true}
)

// Series arithmetic.

func dayX(t time.Time) float64 {
	start := time.Date(t.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
	days := start.AddDate(1, 0, 0).Sub(start).Hours() / 24
	return float64(t.Year()) + (t.Sub(start).Hours()/24+0.5)/days
}

func monthOfX(x float64) string {
	y, m := decimalMonth(x)
	return monthName(monthly{y, m, 0})
}

// monthlyOfPoints averages values by the month their decimal year falls in.
func monthlyOfPoints(ps []point) []monthly {
	type ym struct{ y, m int }
	sum, n := map[ym]float64{}, map[ym]int{}
	for _, p := range ps {
		y, m := decimalMonth(p.X)
		sum[ym{y, m}] += p.Y
		n[ym{y, m}]++
	}
	out := make([]monthly, 0, len(n))
	for k, c := range n {
		out = append(out, monthly{k.y, k.m, sum[k] / float64(c)})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Year < out[j].Year || out[i].Year == out[j].Year && out[i].Month < out[j].Month
	})
	return out
}

func monthlyOfDaily(ds []daily) []monthly {
	ps := make([]point, len(ds))
	for i, d := range ds {
		// The middle of the day, so the 1st isn't counted in the month before.
		ps[i] = point{dayX(d.Date), d.Value}
	}
	return monthlyOfPoints(ps)
}

// annualOf is each year's mean of its months, for years with at least
// minMonths of them. A year still under way is left out with 12.
func annualOf(ms []monthly, minMonths int) []annual {
	var out []annual
	for i := 0; i < len(ms); {
		j, sum := i, 0.0
		for ; j < len(ms) && ms[j].Year == ms[i].Year; j++ {
			sum += ms[j].Value
		}
		if j-i >= minMonths {
			out = append(out, annual{ms[i].Year, sum / float64(j-i)})
		}
		i = j
	}
	return out
}

// annualOfDaily is each complete year's mean of its days: a year with
// data from its first week to its last, so not one still under way, nor
// 1988's sea ice, which is missing for most of January. Before August 1987
// NSIDC has every other day, so half a year's days is enough.
func annualOfDaily(ds []daily) []annual {
	var out []annual
	for i := 0; i < len(ds); {
		j, sum, y := i, 0.0, ds[i].Date.Year()
		for ; j < len(ds) && ds[j].Date.Year() == y; j++ {
			sum += ds[j].Value
		}
		first, last := ds[i].Date, ds[j-1].Date
		if first.YearDay() <= 7 && last.Month() == time.December && last.Day() >= 25 && j-i >= 180 {
			out = append(out, annual{y, sum / float64(j-i)})
		}
		i = j
	}
	return out
}

// baseline is the mean of the years from y0 to y1, or of every year if
// fewer than half of those are there.
func baseline(as []annual, y0, y1 int) float64 {
	sum, n, all := 0.0, 0, 0.0
	for _, a := range as {
		all += a.Value
		if a.Year >= y0 && a.Year <= y1 {
			sum, n = sum+a.Value, n+1
		}
	}
	if n*2 < y1-y0+1 {
		return all / float64(len(as))
	}
	return sum / float64(n)
}

// slope is the least-squares rate of change of y per unit of x.
func slope(ps []point) float64 {
	var sx, sy, sxx, sxy float64
	for _, p := range ps {
		sx, sy, sxx, sxy = sx+p.X, sy+p.Y, sxx+p.X*p.X, sxy+p.X*p.Y
	}
	n := float64(len(ps))
	return (n*sxy - sx*sy) / (n*sxx - sx*sx)
}

func annualPoints(as []annual) []point {
	ps := make([]point, len(as))
	for i, a := range as {
		ps[i] = point{float64(a.Year), a.Value}
	}
	return ps
}

// sameDay averages ds within three days either side of t's month and day
// in each year from y0 to y1, and says how many years had any.
func sameDay(ds []daily, t time.Time, y0, y1 int, median bool) (float64, int) {
	byDate := make(map[time.Time]float64, len(ds))
	for _, d := range ds {
		byDate[d.Date] = d.Value
	}
	var vals []float64
	for y := y0; y <= y1; y++ {
		day := t.Day()
		if t.Month() == time.February && day == 29 {
			day = 28
		}
		c := time.Date(y, t.Month(), day, 0, 0, 0, 0, time.UTC)
		for k := -3; k <= 3; k++ {
			if v, ok := byDate[c.AddDate(0, 0, k)]; ok {
				vals = append(vals, v)
			}
		}
	}
	if len(vals) == 0 {
		return math.NaN(), 0
	}
	if median {
		sort.Float64s(vals)
		n := len(vals)
		if n%2 == 1 {
			return vals[n/2], y1 - y0 + 1
		}
		return (vals[n/2-1] + vals[n/2]) / 2, y1 - y0 + 1
	}
	sum := 0.0
	for _, v := range vals {
		sum += v
	}
	return sum / float64(len(vals)), y1 - y0 + 1
}

// Headline numbers.

// riseStat is the change from the first full year to the newest.
func riseStat(label string, as []annual, u unit) (stat, bool) {
	if len(as) < 2 {
		return stat{}, false
	}
	first, last := as[0], as[len(as)-1]
	return stat{fmt.Sprintf("%s, %d to %d", label, first.Year, last.Year), u.fmt(last.Value - first.Value),
		"the yearly mean"}, true
}

// trendStat is the rate over the whole record and over the last recent
// years.
func trendStat(label string, as []annual, recent int, u unit) (stat, bool) {
	if len(as) < recent+1 {
		return stat{}, false
	}
	last := as[len(as)-1]
	whole := slope(annualPoints(as))
	var late []annual
	for _, a := range as {
		if a.Year > last.Year-recent {
			late = append(late, a)
		}
	}
	return stat{fmt.Sprintf("%s, %d", label, last.Year), u.fmt(last.Value),
		fmt.Sprintf("vs 1961–1990; rising %s mm a year since %d, %s since %d", fixed(whole, 1, false), as[0].Year, fixed(slope(annualPoints(late)), 1, false), late[0].Year)}, true
}

func anomalyStats(label string, ms []monthly, as []annual, u unit, against string) []stat {
	var out []stat
	if n := len(as); n > 0 {
		last, warmest := as[n-1], as[0]
		for _, a := range as {
			if a.Value > warmest.Value {
				warmest = a
			}
		}
		out = append(out, stat{fmt.Sprintf("%s temperature, %d", label, last.Year), u.fmt(last.Value),
			fmt.Sprintf("%s; warmest year %d at %s", against, warmest.Year, u.fmt(warmest.Value))})
	}
	if n := len(ms); n > 0 {
		last := ms[n-1]
		out = append(out, stat{fmt.Sprintf("%s temperature, %s", label, monthName(last)), u.fmt(last.Value), against + ", the newest month"})
	}
	return out
}

// ohcStat is the newest year's heat content, in zettajoules (10²¹ J).
func ohcStat(as []annual, layer string) (stat, bool) {
	n := len(as)
	if n < 2 {
		return stat{}, false
	}
	last, prev := as[n-1], as[n-2]
	return stat{fmt.Sprintf("Ocean heat, %s, %d", layer, last.Year), fixed(last.Value*10, 0, true) + " ZJ",
		fmt.Sprintf("against NCEI's long-term mean; %s ZJ on %d", fixed((last.Value-prev.Value)*10, 0, true), prev.Year)}, true
}

// iceStat is the newest day's extent against the 1981–2010 mean for the
// date, and the lowest yearly minimum.
func iceStat(name string, ds []daily) stat {
	last := ds[len(ds)-1]
	s := stat{Label: fmt.Sprintf("%s sea ice, %s", name, dayName(last.Date)), Value: mkm2.fmt(last.Value)}
	if mean, _ := sameDay(ds, last.Date, 1981, 2010, false); !math.IsNaN(mean) {
		s.Note = fmt.Sprintf("%s against 1981–2010 for the date", unit{"M km²", 2, true, false}.fmt(last.Value-mean))
	}
	lowest := annual{Value: math.Inf(1)}
	for i := 0; i < len(ds); {
		j, lo := i, math.Inf(1)
		for ; j < len(ds) && ds[j].Date.Year() == ds[i].Date.Year(); j++ {
			lo = math.Min(lo, ds[j].Value)
		}
		if y := ds[i].Date.Year(); y > ds[0].Date.Year() && lo < lowest.Value {
			lowest = annual{y, lo}
		}
		i = j
	}
	if !math.IsInf(lowest.Value, 1) {
		if s.Note != "" {
			s.Note += "; "
		}
		s.Note += fmt.Sprintf("record low %s in %d", mkm2.fmt(lowest.Value), lowest.Year)
	}
	return s
}

// riverStat is the newest day's flow against the median for the date
// over every year before.
func riverStat(ds []daily) stat {
	last := ds[len(ds)-1]
	s := stat{Label: "The Mississippi at St. Louis, " + dayName(last.Date), Value: m3s.fmt(last.Value)}
	if med, _ := sameDay(ds, last.Date, ds[0].Date.Year(), last.Date.Year()-1, true); !math.IsNaN(med) && med > 0 {
		s.Note = fmt.Sprintf("%s%% of the median for the date since %d", fixed(last.Value/med*100, 0, false), ds[0].Date.Year())
	}
	return s
}

// Charts.

// seriesChart draws monthly values thin behind their yearly means.
func seriesChart(title, caption, class string, ms []monthly, as []annual, u unit, zero bool) chart {
	axis := unit{Digits: max(u.Digits-1, 0), Signed: u.Signed, Grouped: u.Grouped}
	if u == pH {
		axis.Digits = 2
	}
	c := chart{Title: title, Caption: caption, Format: axis.num, Zero: zero}
	m := line{Class: class, Thin: true}
	for _, x := range ms {
		m.Points = append(m.Points, point{monthX(x.Year, x.Month), x.Value})
	}
	if n := len(ms); n > 0 {
		m.Label = fmt.Sprintf("Monthly, %s: %s", monthName(ms[n-1]), u.fmt(ms[n-1].Value))
	}
	a := line{Class: class}
	byYear := map[int]float64{}
	for _, x := range as {
		a.Points = append(a.Points, point{yearX(x.Year), x.Value})
		byYear[x.Year] = x.Value
	}
	if n := len(as); n > 0 {
		a.Label = fmt.Sprintf("Yearly, %d: %s", as[n-1].Year, u.fmt(as[n-1].Value))
	}
	c.Lines = []line{m, a}
	c.Bands = yearBands(ms, func(y int) string {
		if v, ok := byYear[y]; ok {
			return fmt.Sprintf("%d: %s", y, u.fmt(v))
		}
		return ""
	}, u.fmt)
	return c
}

func ohcChart(shallow, deep []annual) chart {
	zj := func(v float64) string { return fixed(v*10, 0, true) }
	c := chart{
		Title: "Ocean heat content", Caption: "zettajoules (10²¹ J) against NCEI's long-term mean, yearly, in the top 700 m since 1955 and the top 2000 m since Argo (NOAA NCEI)",
		Format: zj, Zero: true,
	}
	byYear := map[int][2]float64{}
	for i, l := range []struct {
		as    []annual
		class string
		name  string
	}{{shallow, "s-ohc", "0–700 m"}, {deep, "s-ohc2", "0–2000 m"}} {
		ln := line{Class: l.class}
		for _, a := range l.as {
			ln.Points = append(ln.Points, point{yearX(a.Year), a.Value})
			v, ok := byYear[a.Year]
			if !ok {
				v = [2]float64{math.NaN(), math.NaN()}
			}
			v[i] = a.Value
			byYear[a.Year] = v
		}
		if n := len(l.as); n > 0 {
			ln.Label = fmt.Sprintf("%s, %d: %s ZJ", l.name, l.as[n-1].Year, zj(l.as[n-1].Value))
		}
		c.Lines = append(c.Lines, ln)
	}
	years := make([]int, 0, len(byYear))
	for y := range byYear {
		years = append(years, y)
	}
	sort.Ints(years)
	for _, y := range years {
		v := byYear[y]
		title := fmt.Sprintf("%d", y)
		if !math.IsNaN(v[0]) {
			title += fmt.Sprintf("\n0–700 m %s ZJ", zj(v[0]))
		}
		if !math.IsNaN(v[1]) {
			title += fmt.Sprintf("\n0–2000 m %s ZJ", zj(v[1]))
		}
		c.Bands = append(c.Bands, band{float64(y), float64(y + 1), title})
	}
	return c
}

// yearBands makes one tooltip per year of monthly data: the year's line
// from head, else its mean of the months present, and its range.
func yearBands(ms []monthly, head func(int) string, format func(float64) string) []band {
	var out []band
	for i := 0; i < len(ms); {
		j, y := i, ms[i].Year
		lo, hi, sum := math.Inf(1), math.Inf(-1), 0.0
		for ; j < len(ms) && ms[j].Year == y; j++ {
			lo, hi, sum = math.Min(lo, ms[j].Value), math.Max(hi, ms[j].Value), sum+ms[j].Value
		}
		title := head(y)
		if title == "" {
			title = fmt.Sprintf("%d: mean %s", y, format(sum/float64(j-i)))
			if j-i < 12 {
				title += fmt.Sprintf(" (%d months)", j-i)
			}
		}
		title += fmt.Sprintf("\nmonthly %s to %s", format(lo), format(hi))
		out = append(out, band{float64(y), float64(y + 1), title})
		i = j
	}
	return out
}
