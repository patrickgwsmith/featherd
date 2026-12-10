# Hydrosphere

Mirror nine ocean, ice and river datasets into a featherd bucket and draw
them on one static page: how high the sea is, how warm and how acidic,
how much sea ice there is at each pole, and how much water a great river
carries. `hydrosphere-sync` is [atmosphere](../atmosphere/README.md)'s
syncer with different sources: a standalone Go program (its own module,
standard library only) that writes through featherd's S3 API.

| source | file | what the page draws |
| ------ | ---- | ------------------- |
| [NOAA LSA](https://www.star.nesdis.noaa.gov/socd/lsa/SeaLevelRise/) | `slr_sla_gbl_free_ref_90.csv`, 39 KB | global mean sea level from satellite altimetry, mm, every ten days since 1993, seasonal cycle removed |
| [PSMSL](https://psmsl.org/data/obtaining/stations/196.php) | `196.rlrdata`, 35 KB | monthly mean sea level at Fort Denison, Sydney, since 1914 |
| [Met Office HadSST4](https://www.metoffice.gov.uk/hadobs/hadsst4/) | `HadSST.4.2.0.0_monthly_GLOBE.csv`, 170 KB | global sea surface temperature, °C against 1961–1990, monthly since 1850 |
| [NOAA NCEI](https://www.ncei.noaa.gov/access/global-ocean-heat-content/) | `h22-w0-700m.dat`, `h22-w0-2000m.dat`, 4 KB and 1 KB | ocean heat content, yearly: the top 700 m since 1955, the top 2000 m since 2005 |
| [Hawaii Ocean Time-series](https://hahana.soest.hawaii.edu/hot/hotco2/hotco2.html) | `HOT_surface_CO2.txt`, 47 KB | surface seawater pH and pCO₂ at Station ALOHA, north of Oʻahu, each cruise since 1988 |
| [NSIDC Sea Ice Index v4](https://nsidc.org/data/g02135) | `N_seaice_extent_daily_v4.0.csv`, `S_…`, 1.9 MB each | Arctic and Antarctic sea ice extent, daily since 1978 |
| [USGS](https://waterdata.usgs.gov/monitoring-location/07010000/) | NWIS daily values, RDB, 2 MB | the Mississippi's daily mean flow at St. Louis since 1861 |

Each run is one conditional GET per file, so nothing is downloaded until a
publisher changes something: sea ice daily, the rest monthly or less.
USGS's service sends no ETag or Last-Modified, so that one file is
fetched in full every run, and compared rather than revalidated.

```
hydrosphere-sync             publishers                                   featherd
  │ GET mut/sources ─────────────────────────────────────────────────────────▶│ validators, sha256s; ETag E
  │ GET each file, at once ──────▶│                                           │
  │   If-None-Match / If-Modified-Since from mut/sources                      │
  │   304: unchanged, nothing more                                            │
  │   200: parse it (an error page or truncated file isn't stored);           │
  │        same sha256 as stored, or the same but for volatile lines:         │
  │        keep the new validators, store nothing                             │
  │ PUT refs/… (each changed file, raw) ─────────────────────────────────────▶│
  │ if any changed, or the page is missing:                                   │
  │   GET refs/… (each file not fetched in full this run) ──────────────────▶│
  │   PUT view/index.html ───────────────────────────────────────────────────▶│
  │ if anything moved: PUT mut/sources   If-Match: E ────────────────────────▶│ ← commit point
```

## Layout

```
hydrosphere bucket  →  data/hydrosphere.sqlite3
├── refs/www.star.nesdis.noaa.gov/socd/lsa/SeaLevelRise/slr/slr_sla_gbl_free_ref_90.csv
├── refs/psmsl.org/data/obtaining/rlr.monthly.data/196.rlrdata
├── refs/www.metoffice.gov.uk/hadobs/hadsst4/data/data/HadSST.4.2.0.0_monthly_GLOBE.csv
├── refs/www.ncei.noaa.gov/data/oceans/woa/DATA_ANALYSIS/3M_HEAT_CONTENT/DATA/basin/yearly/h22-w0-700m.dat
├── refs/www.ncei.noaa.gov/data/oceans/woa/DATA_ANALYSIS/3M_HEAT_CONTENT/DATA/basin/yearly/h22-w0-2000m.dat
├── refs/hahana.soest.hawaii.edu/hot/hotco2/HOT_surface_CO2.txt
├── refs/noaadata.apps.nsidc.org/NOAA/G02135/north/daily/data/N_seaice_extent_daily_v4.0.csv
├── refs/noaadata.apps.nsidc.org/NOAA/G02135/south/daily/data/S_seaice_extent_daily_v4.0.csv
├── refs/waterservices.usgs.gov/nwis/dv/07010000-00060-00003.rdb
├── view/index.html        the page
└── mut/sources            each file's ETag, Last-Modified, sha256, size and when it was stored
```

Files are stored under `refs/<host><path>`, except USGS's, whose URL is a
query; it's stored under a key naming the site, the parameter (00060,
discharge) and the statistic (00003, the daily mean).

```json
{
  "sources": {
    "hadsst": {
      "etag": "\"2a1a8-65fefb7b24500\"",
      "last_modified": "Tue, 10 Nov 2026 17:50:44 GMT",
      "sha256": "…",
      "size": 172456,
      "stored": "2026-12-07T05:44:05Z"
    },
    "usgs-mississippi": {
      "sha256": "…",
      "size": 2033514,
      "content_sha256": "…",
      "stored": "2026-12-07T05:47:21Z"
    },
    …
  }
}
```

## Consistency

As in [atmosphere](../atmosphere/README.md#consistency): files first, the
page next, `mut/sources` last, with `If-Match`; nothing that fails to
parse is stored; one source failing leaves it off the page and the
others go ahead; and keys come only from the fixed source list. One thing
is new:

- **Volatile lines.** USGS's file starts with a `# retrieved:` line giving
  the time and the server that answered, so no two responses are the same
  bytes. A source can name such lines; its state then also keeps
  `content_sha256`, the file's sha256 without them, and a file whose
  content hash matches is treated like one with the same bytes: the copy
  in the bucket is kept, and nothing is written. Every other line,
  comments included, is compared.

## The page

`view/index.html` is static HTML, as in atmosphere: headline numbers,
SVG line charts drawn in Go, and the sources, rendered with
`html/template`. Monthly values are drawn thin behind yearly means, and
hovering over a year shows its mean and its monthly range.

- **Sea level.** The global rise is the satellite record's newest full
  year's mean less 1993's, with NOAA's own trend from the file's header.
  NOAA's file has a column per mission; where two missions overlap during
  calibration, their values are averaged. Sydney's gauge is drawn against
  its 1961–1990 mean, with its least-squares rate over the whole record
  and the last 30 years. A tide gauge measures the sea against the land,
  which can rise or sink too.
- **Temperature and heat.** HadSST4's newest year and month, and the
  warmest year. Ocean heat content is in zettajoules (10²¹ J) against
  NCEI's long-term mean; the headline is the top 2000 m's newest year,
  and its change from the year before.
- **Acidity.** HOT's pH is `pHcalc_insitu`, calculated from DIC and
  alkalinity on every cruise, rather than the measured pH, which starts
  later. The headline gives the least-squares change a decade, and
  seawater pCO₂'s a year, which tracks the air's CO₂ (atmosphere's Mauna
  Loa chart).
- **Sea ice.** Each pole's newest day against the 1981–2010 mean of the
  days within three of the same date, and its lowest yearly minimum.
  Yearly means are only for years with data from the first week to the
  last, so not the year under way, nor 1988, when most of January is
  missing. Before August 1987 there's a value every other day.
- **The river.** The newest day's flow as a share of the median for the
  date (again within three days) over every earlier year. Flows are
  converted from ft³/s to m³/s; days given as words, such as `Ice`, are
  left out.

## Try it

```sh
mkdir -p data && touch data/hydrosphere.sqlite3     # creates the hydrosphere bucket
FEATHERD_AUTH=none go run . --dir data &

cd examples/hydrosphere
make sync
# hydrosphere-sync: synced: 9 stored (noaa-gmsl, psmsl-sydney, hadsst, ohc-700, ohc-2000, hot-co2, nsidc-north, nsidc-south, usgs-mississippi); wrote view/index.html
make sync
# hydrosphere-sync: synced: 9 unchanged (…)

open http://127.0.0.1:8333/hydrosphere/view/index.html
curl -s http://127.0.0.1:8333/hydrosphere/mut/sources
```

| target       | does                                   |
| ------------ | -------------------------------------- |
| `make sync`  | `hydrosphere-sync -once`               |
| `make run`   | `hydrosphere-sync`, syncing every hour |
| `make test`  | `go test`                              |
| `make clean` | remove the binary                      |

Without `-once` it syncs every `-interval` (default 1h). `FEATHERD`,
`BUCKET` (default `hydrosphere`), `AWS_ACCESS_KEY_ID` and
`AWS_SECRET_ACCESS_KEY` work as for [rss-reader](../rss-reader/README.md).

## Deploying

`deploy.conf` deploys it with [`../deploy.sh`](../deploy.sh) to the
`hydrosphere` bucket:

```sh
git push exe main
ssh featherd.exe.xyz bash -s -- hydrosphere < examples/deploy.sh
```

It runs `hydrosphere-sync -once` every 3 hours (`interval` in
`deploy.conf`). The page is published at `:8000/hydrosphere/` and
`mut/sources` at `:8000/hydrosphere/sources.json`. The raw files under
`refs/` stay in the bucket; they're not published.

## Licences

NOAA's, NSIDC's and USGS's data are US government works in the public
domain; each asks to be credited, and the page names and links each.
PSMSL's data is free to use with credit to PSMSL. HadSST4 is © British
Crown copyright, Met Office, under the Open Government Licence. HOT's
data is free to use, citing Dore et al. (2009), as the file's header asks.

## Notes

- **Choosing other places.** The tide gauge and the river are one
  station each, set in `sync.go`: any [PSMSL
  station](https://psmsl.org/data/obtaining/)'s RLR monthly file parses
  the same way (Fremantle is 111), and any USGS site with daily discharge
  works by changing `usgsSite`.
- **Staleness.** NOAA LSA's file was last updated in February 2025, and
  HOT's runs to December 2024 (cruise data is processed in batches). The
  page gives every value's date, and each source's Last-Modified.
- **USGS's legacy service.** `waterservices.usgs.gov` is being replaced
  by `api.waterdata.usgs.gov`, which pages its results. While the old one
  answers, it returns the whole record in one request.
- `go test` here builds featherd from the repository root and runs it
  with SigV4 on, against a fake for the publishers, covering the same
  runs as atmosphere's tests, plus USGS's file served again with a new
  retrieval time and not stored, then with a new day and stored. The
  parsers are tested on each file's quirks: NOAA's overlapping missions,
  PSMSL's `-99999` and flags, HOT's `-999` and two-digit years, NSIDC's
  every-other-day years, 1988's gap and commas in its last column, and
  USGS's `Ice`.
- `s3.go` and `chart.go` are atmosphere's.
