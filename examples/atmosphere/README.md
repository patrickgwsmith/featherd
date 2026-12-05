# Atmosphere

Mirror four climate datasets into a featherd bucket and draw them on one
static page: global temperature, carbon dioxide and methane in the air, and
the CO₂ and methane the world emits. `atmosphere-sync` is a standalone Go
program (its own module, standard library only) that writes through
featherd's S3 API, like [cve](../cve/README.md).

| source | file | what the page draws |
| ------ | ---- | ------------------- |
| [NASA GISTEMP v4](https://data.giss.nasa.gov/gistemp/) | `GLB.Ts+dSST.csv`, 13 KB | global land-ocean temperature anomaly, °C against 1951–1980, monthly and yearly since 1880 |
| [NOAA GML](https://gml.noaa.gov/ccgg/trends/) | `co2_mm_mlo.csv`, 39 KB | CO₂ at Mauna Loa, ppm, monthly since 1958, and with the seasonal cycle removed |
| [NOAA GML](https://gml.noaa.gov/ccgg/trends_ch4/) | `ch4_mm_gl.csv`, 24 KB | CH₄, global marine surface mean, ppb, monthly since 1983, and its trend |
| [Our World in Data](https://github.com/owid/co2-data) | `owid-co2-data.csv`, 15 MB | the world's CO₂ (fossil fuels and industry) and methane emissions since 1850, and the 15 largest emitters |

Each run is one conditional GET per file, so nothing is downloaded until a
publisher changes something: GISTEMP and NOAA update monthly, OWID a few
times a year.

```
atmosphere-sync              publishers                                   featherd
  │ GET mut/sources ─────────────────────────────────────────────────────────▶│ validators, sha256s; ETag E
  │ GET each file, at once ──────▶│                                           │
  │   If-None-Match / If-Modified-Since from mut/sources                      │
  │   304: unchanged, nothing more                                            │
  │   200: parse it (an error page or truncated file isn't stored);           │
  │        same sha256 as stored: keep the new validators, store nothing      │
  │ PUT refs/<host><path> (each changed file, raw) ──────────────────────────▶│
  │ if any changed, or the page is missing:                                   │
  │   GET refs/… (each file not fetched in full this run) ──────────────────▶│
  │   PUT view/index.html ───────────────────────────────────────────────────▶│
  │ if anything moved: PUT mut/sources   If-Match: E ────────────────────────▶│ ← commit point
```

## Layout

```
atmosphere bucket  →  data/atmosphere.sqlite3
├── refs/data.giss.nasa.gov/gistemp/tabledata_v4/GLB.Ts+dSST.csv
├── refs/gml.noaa.gov/webdata/ccgg/trends/co2/co2_mm_mlo.csv
├── refs/gml.noaa.gov/webdata/ccgg/trends/ch4/ch4_mm_gl.csv
├── refs/raw.githubusercontent.com/owid/co2-data/master/owid-co2-data.csv
├── view/index.html        the page
└── mut/sources            each file's ETag, Last-Modified, sha256, size and when it was stored
```

```json
{
  "sources": {
    "gistemp": {
      "etag": "\"3257-65fec66f3cb7f\"",
      "last_modified": "Tue, 10 Nov 2026 13:53:24 GMT",
      "sha256": "a7b1939db2e7e484c798e925e0f07f8184356c52ac0e7ce264adcd0f25e81253",
      "size": 12887,
      "stored": "2026-12-05T05:47:46Z"
    },
    …
  }
}
```

The files are stored exactly as served, so featherd's ETag for each is its
sha256, and anyone can read the copy instead of the publisher's.

## Consistency

- **Files first, state last.** A file is stored, then the page is drawn,
  then `mut/sources` moves. If a `PUT` fails, the run stops before the
  state, and the next run fetches and stores the same files again.
  Storing a file again just replaces it.
- **Nothing broken is stored.** A 200 is parsed before it's stored: the
  header has to name the columns the page reads, and there have to be at
  least 100 years or months of values. A maintenance page, or a download
  cut short, is logged as a failure, and its state doesn't move.
- **One source failing doesn't hold up the rest.** The others are stored
  and the page drawn without it, from the copy in the bucket if there is
  one. The summary line names it (`1 failed (owid-co2)`), and the next run
  tries it again. Only if every source fails does the run fail.
- **Validators only for what's stored.** A source with no copy is fetched
  unconditionally. If a copy goes missing from the bucket, the next run
  that draws the page notices, drops its state, and the run after fetches
  it in full.
- **Two syncers** store the same files; the second to write `mut/sources`
  gets 412 and reports it.
- **Keys come only from the four source URLs**, so nothing a publisher
  serves can write anywhere else in the bucket.

## The page

`view/index.html` is static HTML: the numbers, four line charts drawn in
Go as inline SVG, and a table, rendered with `html/template` so no file's
text can inject markup. It's redrawn only when a file changed or the page
is missing.

- **Headline numbers**: the newest full year's and the newest month's
  temperature anomaly, and the warmest year; the newest monthly CO₂ and
  CH₄, with the change from the same month a year before; and the world's
  CO₂ and methane emissions in OWID's newest year with each.
- **Charts.** Monthly values are drawn thin, behind the yearly mean
  (temperature) or the deseasonalized line (CO₂) or trend (CH₄). Hovering
  over a year shows its mean and its monthly range, and the legend gives
  each line's newest value as text, so Find sees it. Light and dark styles
  follow the system's.
- **Emissions** are OWID's world rows: `co2`, fossil fuels and industry,
  not land use, and `methane`, in CO₂ equivalents over 100 years, from
  1850, where OWID's methane starts.
- **The largest emitters** are OWID's countries (rows with an ISO code,
  which regions, income groups and international transport don't have) in
  the newest year with a world CO₂ total, by CO₂, with tonnes per person
  and share of the world. Methane lags a year or so behind CO₂, so its
  column is from the newest year with a world methane total, and its header
  says which.

## Try it

```sh
mkdir -p data && touch data/atmosphere.sqlite3     # creates the atmosphere bucket
FEATHERD_AUTH=none go run . --dir data &

cd examples/atmosphere
make sync
# atmosphere-sync: synced: 4 stored (gistemp, noaa-co2, noaa-ch4, owid-co2); wrote view/index.html
make sync
# atmosphere-sync: synced: 4 unchanged (gistemp, noaa-co2, noaa-ch4, owid-co2)

open http://127.0.0.1:8333/atmosphere/view/index.html
curl -s http://127.0.0.1:8333/atmosphere/mut/sources
```

| target       | does                                   |
| ------------ | -------------------------------------- |
| `make sync`  | `atmosphere-sync -once`                |
| `make run`   | `atmosphere-sync`, syncing every hour  |
| `make test`  | `go test`                              |
| `make clean` | remove the binary                      |

Without `-once` it syncs every `-interval` (default 1h). `FEATHERD`,
`BUCKET` (default `atmosphere`), `AWS_ACCESS_KEY_ID` and
`AWS_SECRET_ACCESS_KEY` work as for [rss-reader](../rss-reader/README.md).
The OWID file is about 15 MB, under featherd's default
`--max-object-bytes` of 20 MiB; a file larger than that is refused before
it's stored.

## Deploying

`deploy.conf` deploys it with [`../deploy.sh`](../deploy.sh) to the
`atmosphere` bucket:

```sh
git push exe main
ssh featherd.exe.xyz bash -s -- atmosphere < examples/deploy.sh
```

It runs `atmosphere-sync -once` every 3 hours (`interval` in
`deploy.conf`); a run is four conditional GETs when nothing
changed. The page is published at `:8000/atmosphere/` and `mut/sources` at
`:8000/atmosphere/sources.json`. The raw files under `refs/` stay in the
bucket; they're not published.

## Licences

NASA's and NOAA's data are US government works in the public domain; both
ask to be credited, and the page names and links each. Our World in Data's
CO₂ dataset is [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/),
built mostly from the Global Carbon Project's and Jones et al.'s data,
which it credits in its codebook.

## Notes

- `go test` here builds featherd from the repository root and runs it with
  SigV4 on, against a fake for the four publishers. It covers a first
  sync storing each file byte for byte, an up-to-date run sending the
  validators and writing nothing, a changed file redrawing the page, new
  validators on the same bytes, a failed and a broken source left out and
  then stored once they're back, every source failing, a missing page
  redrawn from the copies, a missing copy refetched, and two syncers
  racing on `mut/sources`. The parsers are tested on each file's quirks:
  GISTEMP's `***` and `-.19`, NOAA's `#` comments and `-99.99`, and OWID's
  quoted names and regions without ISO codes.
- `s3.go` is cve-sync's client.
