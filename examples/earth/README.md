# Earth

One page for the air, the water and the people, and where they meet.
`earth-sync` reads the files [atmosphere](../atmosphere/README.md) and
[hydrosphere](../hydrosphere/README.md) mirror straight from their
buckets, mirrors the UN's population data itself, and draws them all on
one static page. It's a standalone Go program (its own module, standard
library only) that speaks featherd's S3 API.

| part | from | what the page draws |
| ---- | ---- | ------------------- |
| Air | atmosphere's bucket, 4 files | global temperature, CO₂ and methane, the world's emissions and the largest emitters, as on atmosphere's page |
| Water | hydrosphere's bucket, 9 files | sea level, sea temperature, ocean heat and pH, sea ice and the Mississippi, as on hydrosphere's page |
| People | [UN World Population Prospects 2024](https://population.un.org/wpp/), `WPP2024_Demographic_Indicators_Medium.csv.gz`, 16.5 MB | population by region, births and deaths, children per woman, life expectancy and median age, 1950–2100, and the most populous countries |
| Connections | two of the above at once | seawater CO₂ and pH against CO₂ in the air, sea surface against global temperature, Arctic sea ice against global temperature, and CO₂ emitted per person |

A file read from another example's bucket isn't copied: each file is
fetched from its publisher once, by the example that mirrors it, and kept
once.

```
earth-sync                          featherd                                 the UN
  │ GET earth/mut/sources ───────────▶│ ETags and sha256s; ETag E
  │ at once:
  │   GET atmosphere/refs/…  ─────────▶│ 13 files, If-None-Match: featherd's ETag
  │   GET hydrosphere/refs/… ─────────▶│ 304: unchanged
  │   GET WPP2024_…csv.gz ──────────────────────────────────────────────────▶│ If-None-Match / If-Modified-Since
  │   each 200 is parsed first; one that doesn't parse is left out
  │ PUT earth/refs/population.un.org/… (if the UN's file changed) ─▶│
  │ if anything changed, or the page is missing:
  │   GET each file not fetched in full this run ─▶│
  │   PUT earth/view/index.html ──────▶│
  │ if anything moved: PUT earth/mut/sources  If-Match: E ─▶│ ← commit point
```

## Layout

```
earth bucket  →  data/earth.sqlite3
├── refs/population.un.org/wpp/assets/Excel Files/1_Indicator (Standard)/CSV_FILES/WPP2024_Demographic_Indicators_Medium.csv.gz
├── view/index.html        the page
└── mut/sources            each file's ETag, sha256, size and when this copy was first drawn
```

For a file in another bucket, the ETag in `mut/sources` is featherd's,
the file's sha256 in quotes, so the next run's `If-None-Match` is a 304
until atmosphere or hydrosphere stores a new copy. earth only reads
those buckets; it never writes to them.

## Consistency

- **Files first, state last**, as in atmosphere: the UN's file is
  stored, then the page drawn, then `mut/sources` moved. A failure
  anywhere leaves the state behind, and the next run does it again.
- **Nothing broken is drawn.** Each file is parsed before it's used, with
  atmosphere's and hydrosphere's own parsers (copied), so a file they'd
  refuse, earth refuses too. The UN's has to be gzip with the columns the
  page reads, at least 100 years for the world, all six regions and 150
  countries.
- **A missing file is left out.** If atmosphere or hydrosphere isn't
  deployed, or hasn't stored a file yet, the run logs it (`1 failed
  (hot-co2)`), the page leaves out what needs it, and the Sources list
  says `not in the hydrosphere bucket yet`. Connections needing it are
  left out too. Only if every file fails does the run fail.
- **A copy that disappears** is dropped from the state when the page is
  next drawn, and read in full once it's back.
- **Two syncers**: the second to write `mut/sources` gets 412.

## The page

Static HTML, like atmosphere's: headline numbers, inline SVG charts and
tables, rendered with `html/template`, light and dark. A link at the top
jumps to each part.

- **People.** The headline year is the current year, so past 2023 it's
  the UN's medium projection, and says so. Charts are solid to 2023,
  where the UN's estimates end, and dashed after. Hovering over a year
  gives every line's value. Fertility is drawn for the world, India,
  China, the United States, Nigeria and Japan (`fertilityCountries` in
  `people.go`), against a grey line at 2.1. The table of the 15 most
  populous countries adds OWID's CO₂ per person, matched by ISO code.
- **Connections.** Each is a least-squares fit over the years both files
  have, with its correlation r: µatm of seawater CO₂ at ALOHA per ppm in
  the air at Mauna Loa (about 1: the surface ocean keeps pace), the
  ocean's pH per 100 ppm, °C of sea surface warming per °C of global
  warming (GISTEMP rebased to 1961–1990, HadSST's baseline), and M km² of
  Arctic sea ice per °C. The pH and sea-ice fits are drawn as scatter
  charts, a dot per year with its values on hover, and the fitted line.
  Per-person CO₂ is OWID's world total over the UN's world population.

From the live sources on 7 December 2026: 8.30 billion people, 132.5 M
births and 2.23 children per woman this year; +0.98 µatm of seawater CO₂
per ppm in the air (r = 0.98), −0.095 pH per 100 ppm (r = −0.98), 0.87 °C
of sea surface warming per °C globally (r = 0.98), −2.18 M km² of Arctic
ice per °C (r = −0.91), and 4.74 t of CO₂ per person in 2025.

## Try it

earth needs atmosphere's and hydrosphere's buckets filled first:

```sh
mkdir -p data && touch data/earth.sqlite3
FEATHERD_AUTH=none go run . --dir data &

(cd examples/atmosphere && make sync)
(cd examples/hydrosphere && make sync)
cd examples/earth
make sync
# earth-sync: synced: 1 stored (un-wpp), 13 read (gistemp, …, usgs-mississippi); wrote view/index.html
make sync
# earth-sync: synced: 14 unchanged (gistemp, …, un-wpp)

open http://127.0.0.1:8333/earth/view/index.html
```

| target       | does                                |
| ------------ | ----------------------------------- |
| `make sync`  | `earth-sync -once`                 |
| `make run`   | `earth-sync`, syncing every hour   |
| `make test`  | `go test`                           |
| `make clean` | remove the binary                   |

`FEATHERD`, `BUCKET` (default `earth`), `AWS_ACCESS_KEY_ID` and
`AWS_SECRET_ACCESS_KEY` work as for the other examples;
`ATMOSPHERE_BUCKET` and `HYDROSPHERE_BUCKET` name the buckets to read
(default `atmosphere` and `hydrosphere`). The same key pair has to be able
to read all three, as `deploy.sh`'s single key pair can.

## Deploying

```sh
git push exe main
ssh featherd.exe.xyz bash -s -- atmosphere hydrosphere earth < examples/deploy.sh
```

It runs every 3 hours (`interval` in `deploy.conf`) and is published at
`:8000/earth/`, with `mut/sources` at `:8000/earth/sources.json`.

## Licences

World Population Prospects 2024 is © United Nations, DESA, Population
Division, under [CC BY 3.0 IGO](https://creativecommons.org/licenses/by/3.0/igo/).
The rest are as in atmosphere's and hydrosphere's READMEs; the page names
and links every source.

## Notes

- **The UN's file is 16.5 MB**, under featherd's default
  `--max-object-bytes` of 20 MiB. Its rows for 2101 have only the
  population on 1 January, and are skipped.
- **Next revision.** The URL and `wppLastEstimate` (2023) are for WPP
  2024. When the UN publishes the next one, both change together.
- **The page is about 580 KB**, the two others' pages together plus the
  population charts' tooltips.
- `go test` builds featherd from the repository root and runs it with
  SigV4 on. It fills an `atmosphere` and a renamed hydrosphere bucket
  with atmosphere's and hydrosphere's test fixtures, and fakes the UN. It
  covers a first run reading 13 files and storing one, an up-to-date run
  of 304s writing nothing, a file changed in another bucket redrawing the
  page (and the same bytes stored again not), missing and broken files
  left out and then drawn once they're back, a copy deleted later, every
  file failing, a missing page redrawn, and two syncers racing. The
  parser tests cover WPP's byte order mark, quoted names, 2101 and the
  groupings it leaves out.
- `s3.go` is atmosphere's with `getIf` and `in`; `chart.go` is
  atmosphere's with dashed projections, scatter dots and an x axis that
  isn't years. The parsers in `parse.go` are atmosphere's and
  hydrosphere's, copied.
