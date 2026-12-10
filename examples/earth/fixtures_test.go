package main

import (
	"fmt"
	"strings"
	"time"
)

// The fixtures for atmosphere's and hydrosphere's files are theirs,
// copied from their tests.

func gistempCSV(last float64) string {
	var b strings.Builder
	b.WriteString("Land-Ocean: Global Means\nYear,Jan,Feb,Mar,Apr,May,Jun,Jul,Aug,Sep,Oct,Nov,Dec,J-D,D-N,DJF,MAM,JJA,SON\n")
	for y := 1880; y <= 2025; y++ {
		v := float64(y-1950) / 100
		if y == 2025 {
			v = last
		}
		fmt.Fprintf(&b, "%d", y)
		for range 12 {
			fmt.Fprintf(&b, ",%.2f", v)
		}
		fmt.Fprintf(&b, ",%.2f,***,***,***,***,***\n", v)
	}
	b.WriteString("2026,1.08,1.23,1.30,1.16,1.13,1.18,1.24,1.42,1.39,1.55,***,***,***,***,1.12,1.20,1.28,***\n")
	return b.String()
}

func noaaCSV(trendCol string, start float64) string {
	var b strings.Builder
	b.WriteString("# NOAA GML\n# -99.99 is missing\n")
	fmt.Fprintf(&b, "year,month,decimal,average,%s,unc\n\n", trendCol)
	v := start
	for y := 1983; y <= 2026; y++ {
		for m := 1; m <= 12; m++ {
			if y == 2026 && m > 10 {
				break
			}
			avg := fmt.Sprintf("%.2f", v)
			if y == 1990 && m == 6 {
				avg = "-99.99"
			}
			fmt.Fprintf(&b, "%d,%d,%.4f,%s,%.2f,-9.99\n", y, m, monthX(y, m), avg, v+1)
			v += 0.25
		}
	}
	return b.String()
}

func owidCSV() string {
	var b strings.Builder
	b.WriteString("country,year,iso_code,population,co2,co2_per_capita,methane,share_global_co2\n")
	for y := 1850; y <= 2025; y++ {
		methane := fmt.Sprintf("%d", 1000+y-1850)
		if y == 2025 {
			methane = ""
		}
		fmt.Fprintf(&b, "World,%d,,,%d,,%s,100\n", y, 200*(y-1849), methane)
	}
	b.WriteString("Asia,2025,,,20000,,,50\n")
	b.WriteString("Atlantis,2024,ATL,,1,1,7,0.1\n")
	b.WriteString("Atlantis,2025,ATL,,1200,9.5,,3.4\n")
	b.WriteString(`"Big <b>Land</b>, Rep.",2024,BIG,,1,1,1234.5,0.1` + "\n")
	b.WriteString(`"Big <b>Land</b>, Rep.",2025,BIG,,30000.4,12.25,,40` + "\n")
	b.WriteString("Nowhere,2025,NOW,,,,,\n")
	return b.String()
}

// lsaCSV has a cycle every ten days from 1993 to February 2025, rising
// 3 mm a year, with Jason-1 overlapping TOPEX for 2002; 1993 is at 0 and
// 2024, the newest full year, at rise.
func lsaCSV(rise float64) string {
	var b strings.Builder
	b.WriteString("#title = mean sea level anomaly global ocean (Annual signals removed)\n#trend = 3.11 mm/year (no glacial isostatic adjustment correction)\n")
	b.WriteString("year,TOPEX/Poseidon,Jason-1,Jason-2,Jason-3,Sentinel-6MF\n")
	for x := 1993.01; x < 2025.15; x += 10.0 / 365.25 {
		v := (x - 1993) * 3
		switch int(x) {
		case 1993:
			v = 0
		case 2024:
			v = rise
		}
		switch {
		case x < 2002:
			fmt.Fprintf(&b, "%.5f,%.2f,,,,\n", x, v)
		case x < 2003:
			fmt.Fprintf(&b, "%.5f,%.2f,%.2f,,,\n", x, v-1, v+1)
		default:
			fmt.Fprintf(&b, "%.5f,,,,,%.2f\n", x, v)
		}
	}
	return b.String()
}

// psmslData runs from June 1914 to January 2025 at 7000 mm plus a
// millimetre a year, but 2024 at 7100, with a missing month and a
// flagged one.
func psmslData() string {
	var b strings.Builder
	for y := 1914; y <= 2025; y++ {
		for m := 1; m <= 12; m++ {
			if y == 1914 && m < 6 || y == 2025 && m > 1 {
				continue
			}
			v, flag := 7000+(y-1914), "000"
			if y == 2024 {
				v = 7100
			}
			switch {
			case y == 1950 && m == 3:
				v = -99999
			case y == 1960 && m == 4:
				v, flag = 1, "001"
			}
			fmt.Fprintf(&b, "%11.4f;%6d;%2d;%s\n", float64(y)+(float64(m)-0.5)/12, v, 0, flag)
		}
	}
	return b.String()
}

func hadsstCSV(y2025 float64) string {
	var b strings.Builder
	b.WriteString("year,month,anomaly,total_uncertainty\n")
	for y := 1850; y <= 2026; y++ {
		for m := 1; m <= 12; m++ {
			if y == 2026 && m > 10 {
				break
			}
			v := float64(y-1950) / 200
			if y == 2025 {
				v = y2025
			}
			if y == 2026 && m == 10 {
				v = 1.21
			}
			fmt.Fprintf(&b, "%d,%d,%.6f,0.03\n", y, m, v)
		}
	}
	return b.String()
}

func ohcDat(from int, last float64) string {
	var b strings.Builder
	b.WriteString("    YEAR      WO    WOse      NH    NHse      SH    SHse\n")
	for y := from; y <= 2025; y++ {
		v := float64(y-2000) / 2
		if y == 2024 {
			v = last - 2.2
		}
		if y == 2025 {
			v = last
		}
		fmt.Fprintf(&b, "%d.500 %7.3f   0.500   1.000   0.100   1.000   0.100\n", y, v)
	}
	return b.String()
}

// hotTxt has a cruise a month from November 1988 to December 2024, pH
// falling 0.002 a year from 8.11, pCO₂ rising 2 µatm a year from 330, and
// a cruise with neither.
func hotTxt() string {
	var b strings.Builder
	b.WriteString("HOT_surface_CO2.txt\t\t\nHawaii Ocean Time-series surface CO2 system data product\t\t\n\t\t\n")
	b.WriteString("cruise\tdays\tdate\ttemp\tpHmeas_insitu\tpHcalc_insitu\tpCO2calc_insitu\tnotes\n")
	n := 0
	for y := 1988; y <= 2024; y++ {
		for m := 1; m <= 12; m++ {
			if y == 1988 && m < 11 {
				continue
			}
			n++
			dt := time.Date(y, time.Month(m), 15, 0, 0, 0, 0, time.UTC)
			k := float64(y-1988) + float64(m-1)/12
			ph, pco2 := fmt.Sprintf("%.4f", 8.11-0.002*k), fmt.Sprintf("%.1f", 330+2*k)
			if y == 2000 && m == 5 {
				ph, pco2 = "-999", "-999"
			}
			fmt.Fprintf(&b, "%d\t%d\t%s\t25.1\t-999\t%s\t%s\tabc\n", n, n*30, dt.Format("2-Jan-06"), ph, pco2)
		}
	}
	return b.String()
}

// nsidcCSV runs from 26 October 1978 to 5 December 2026, every other day
// until August 1987, with most of January 1988 missing, at 12 M km² but
// 2012's 15 September at 3.34 and the last day at last.
func nsidcCSV(last float64) string {
	var b strings.Builder
	b.WriteString("Year, Month, Day,     Extent,    Missing, Source Data\n")
	b.WriteString("YYYY,    MM,  DD, 10^6 sq km, 10^6 sq km, Source data product web sites: http://nsidc.org/data/nsidc-0081.html\n")
	end := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	for d := time.Date(1978, 10, 26, 0, 0, 0, 0, time.UTC); !d.After(end); {
		v := 12.0
		switch {
		case d.Equal(end):
			v = last
		case d.Equal(time.Date(2012, 9, 15, 0, 0, 0, 0, time.UTC)):
			v = 3.34
		}
		if !(d.Year() == 1988 && d.Month() == 1 && d.Day() < 13) {
			fmt.Fprintf(&b, "%d,    %02d,  %02d,     %6.3f,      0.000,\"['/a/%s.bin', '/b/%s.bin']\"\n", d.Year(), d.Month(), d.Day(), v, d.Format("20060102"), d.Format("20060102"))
		}
		if d.Before(time.Date(1987, 8, 20, 0, 0, 0, 0, time.UTC)) {
			d = d.AddDate(0, 0, 2)
		} else {
			d = d.AddDate(0, 0, 1)
		}
	}
	return b.String()
}

// usgsRDB runs daily from 1990 to 5 December 2026 at 100 000 ft³/s, with
// a day of "Ice", and the last day at last.
func usgsRDB(retrieved string, last int) string {
	var b strings.Builder
	b.WriteString("# ------- WARNING -------\n#\n# retrieved: 2026-12-07 " + retrieved + " -05:00\t(natwebcaas01)\n#\n")
	b.WriteString("agency_cd\tsite_no\tdatetime\t75971_00060_00003\t75971_00060_00003_cd\n5s\t15s\t20d\t14n\t10s\n")
	end := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	for d := time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC); !d.After(end); d = d.AddDate(0, 0, 1) {
		v := "100000"
		switch {
		case d.Equal(end):
			v = fmt.Sprint(last)
		case d.Equal(time.Date(2001, 1, 9, 0, 0, 0, 0, time.UTC)):
			v = "Ice"
		}
		fmt.Fprintf(&b, "USGS\t07010000\t%s\t%s\tA\n", d.Format("2006-01-02"), v)
	}
	return b.String()
}
