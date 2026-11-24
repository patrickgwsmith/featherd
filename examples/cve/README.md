# CVE mirror

Mirror the CVE records in
[CVEProject/cvelistV5](https://github.com/CVEProject/cvelistV5) into a
featherd bucket, one JSON object per CVE, at the same path as in the
repository. `cve-sync` is a standalone Go program (its own module, standard
library only). It writes through featherd's S3 API, so featherd stores each
record's sha256 ETag and `Content-Type: application/json` as it does for
any `PUT`.

It never clones the repository or parses git packs. It needs only HEAD's
commit, and after that everything is a plain file read from
raw.githubusercontent.com pinned to that commit:

```
cve-sync                    github.com / raw.githubusercontent.com      featherd
  │ GET mut/sync ─────────────────────────────────────────────────────────▶│ commit C0, fetch_time T0, ETag E
  │ GET cvelistV5.git/info/refs ──▶│ pkt-lines: "C1 HEAD"                   │
  │   (C1 == C0: up to date, stop)                                          │
  │ GET C1/cves/deltaLog.json ────▶│ newest delta first;                    │
  │   read until fetchTime <= T0, then hang up                              │
  │ for each record new or updated since T0, once, -parallel at a time:     │
  │   GET C1/cves/2026/120xxx/CVE-2026-120339.json ──▶│                     │
  │   PUT cves/2026/120xxx/CVE-2026-120339.json ──────────────────────────▶│
  │ GET C1/cves/deltaLog.json again ──▶│ until both views are full          │
  │   GET each CVE listed, newest first ──────────────────────────────────▶│ (read back for titles, severity)
  │ PUT mut/chart (CVEs published in the last 32 days) ───────────────────▶│
  │ PUT view/all.html, feed.xml, index.html, high.html, high.xml ─────────▶│
  │ PUT mut/vendor/{apple,…,postgresql,curl} (their records) ─────────────▶│
  │ GET support.apple.com, source.android.com pages cited ──▶ PUT refs/… ──▶│
  │ PUT view/{apple,…,postgresql,curl}.html and .xml ────────────────────▶│
  │ PUT view/kev.html, kev.xml (the newest KEV copy, records read back) ──▶│
  │ PUT mut/sync commit=C1 fetch_time=T1   If-Match: E ───────────────────▶│ ← commit point
```

## Layout

```
cve bucket  →  data/cve.sqlite3
├── cves/{year}/{n/1000}xxx/CVE-{year}-{n}.json   one record, as in the repository
├── view/all.html                                the newest new or updated CVEs
├── view/feed.xml                                the same, as an Atom feed
├── view/index.html                              the home page: the newest of those rated HIGH or CRITICAL
├── view/high.html                               the same page, at its old address
├── view/high.xml                                the same, as an Atom feed
├── view/apple.html, view/apple.xml              the newest CVEs Apple assigned, with their notes
├── view/android.html, view/android.xml          the same for Android, with bulletins and OSV
├── view/linux.html, view/linux.xml              the Linux kernel's, HIGH and CRITICAL only
├── view/microsoft.html, view/microsoft.xml      Microsoft's
├── view/chrome.html, view/chrome.xml            Chrome's
├── view/go.html, view/go.xml                    Go's
├── view/apache.html, view/apache.xml            the Apache Software Foundation's
├── view/openssl.html, view/openssl.xml          OpenSSL's
├── view/sqlite.html, view/sqlite.xml            those affecting SQLite
├── view/nginx.html, view/nginx.xml              those affecting nginx
├── view/postgresql.html, view/postgresql.xml    PostgreSQL's
├── view/curl.html, view/curl.xml                curl's, the tool and libcurl
├── view/kev.html, view/kev.xml                  the CVEs added to CISA KEV most recently
├── refs/support.apple.com/en-us/122716.html     an Apple security note, raw HTML as served
├── refs/source.android.com/docs/security/bulletin/2026/2026-06-01.html
├── refs/osv/Android/ASB-A-351830787.json        an OSV Android entry, as served
├── refs/www.cisa.gov/sites/default/files/feeds/known_exploited_vulnerabilities.json
├── refs/github.com/cisagov/kev-data/known_exploited_vulnerabilities.json
├── mut/vendor/apple, …/postgresql, …/curl     each vendor's records, newest first
├── mut/chart                                    CVEs published in the last 32 days, for the charts
├── mut/osv/Android                              OSV's newest modified, ETag, and aliases
├── mut/kev                                      each KEV source's ETag or commit, and release
└── mut/sync                                     the commit and newest delta synced
```

```
commit=8c0afd8e6690f268088105f7052ff97a33553290
fetch_time=2026-11-02T04:16:50.952Z
synced_at=2026-11-02T04:18:49Z
```

## Consistency

- **Records first, state last.** `mut/sync` moves only after every record
  from the deltas it covers is stored. If a fetch or `PUT` fails, the state
  stays put, and the next run repeats those deltas. Storing a record again
  just replaces it.
- **One snapshot.** `deltaLog.json` and every record are read at the same
  commit. A record changed in several deltas is fetched once, at its newest
  version.
- **Two syncers** both store the same records; the second to write
  `mut/sync` gets 412 and reports it.
- **Keys come only from `recordPath`**, which accepts nothing but
  `cves/YYYY/NNNxxx/CVE-YYYY-N.json`, so `deltaLog.json` can't write
  anywhere else in the bucket.

## The views

Each sync also writes two views, each a page of `-view` (default 2,000,
enough to search a page with the browser's Find) CVEs and an Atom feed of
the newest 500 of them:

The static HTML pages share a sidebar of list links beside the CVE records.
On narrow screens, the links wrap above the records.

- `view/all.html` and `view/feed.xml`: the newest CVEs that
  `deltaLog.json` lists as new or updated.
- `view/index.html` and `view/high.xml`: the newest of those rated HIGH or
  CRITICAL, and not rejected. This is the home page. It's also written to
  `view/high.html`, its old address, so links to that still work.

They're a projection, rewritten with plain `PUT`s on every sync:

- **Read after the records.** Once the records are stored,
  `deltaLog.json` is read again from the top, and each CVE listed is read
  back from the bucket in batches until both views are full. The first
  view needs only the newest few hourly entries. The high view reads on
  further, since most CVEs aren't HIGH or CRITICAL, up to 30 days
  before the newest entry, all of `deltaLog.json`. A bucket missing
  records, one never seeded, may read all 30 days every sync. Each CVE appears once, at its newest listing, as
  *new* or *updated*.
- **Updates count.** Many CVEs are only scored later, often by CISA's ADP,
  in an update. Because records are read back at the version just
  stored, such a CVE joins the high view when that update lands, and its
  `<updated>` moves so a reader shows it again.
- **Severity** is the CNA's newest CVSS version, else an ADP's. A score
  with no `baseSeverity` gets its range's level (CVSS 2 tops out at
  HIGH).
- **Titles come from the bucket.** Each record is read back from featherd,
  not GitHub, for its title (or first line of its description), CVSS
  severity (the CNA's newest version, else an ADP's such as CISA's),
  assigner, dates, and whether it's rejected. A record that isn't in the
  bucket is left out, so an unseeded bucket's view only covers what it has.
- **Atom, for updates.** Each entry's `<id>` is the CVE's cve.org URL and
  its `<updated>` the record's `dateUpdated`, so a reader shows an updated
  CVE as the same entry changed, not a new one. Entries have a `new` or
  `updated` category, plus `rejected`, and link to cve.org and to the
  record's JSON at the commit.
- **Before the state.** The views are written before `mut/sync`, so a failed
  write is retried by the next run. An up-to-date run writes them only if
  `view/high.xml` (written last) or `view/all.html` is missing, as in a
  bucket that was just seeded or is from before the home page showed only
  HIGH and CRITICAL.
- The page is rendered with `html/template` and the feed with
  `encoding/xml`, so a record's text can't inject markup.

## Charts

Every page has a line chart above its list: how many CVEs were published
on each of the last 30 full days (UTC), one line per severity (CRITICAL,
HIGH, MEDIUM, LOW, unscored). Today is left out, as its count isn't
complete. A vendor page counts its own CVEs, and the home page and the
Linux page only HIGH and CRITICAL; a severity with no CVEs gets no line.
The total isn't drawn as a line, but with more than one line, the legend
and the tooltips give it too. `kev.html`'s chart is of
the CVEs added to the catalog each day, from its `dateAdded`.

- **Inline SVG.** Each chart is drawn in Go when the page is written, so
  the pages stay static HTML, with no script. Hovering over a day shows its
  counts, and the legend gives each line's 30-day total as text, so Find
  sees it. Light and dark styles follow the tags' colours.
- **Sidebar sparklines.** Each link in the sidebar has a sparkline of its
  page's chart total over the same 30 days, and every sparkline is drawn
  to one scale, the busiest list's peak day, so the lists' volumes can be
  compared: All fills its box, and a quiet page like Go stays near the
  bottom. Hovering shows the 30-day total and peak. A page's sidebar is
  drawn when the page is written, so on a run that rewrites only the
  `kev.html` page, the others' Known exploited sparkline catches up at the
  next sync with new CVEs.
- **Its own index.** The pages list the newest *new or updated* CVEs, which
  for `all.html` is about a day's worth, so the charts aren't counted from
  them. `mut/chart` has one line per CVE published in the last 32 days:
  `datePublished`, ID, severity and the vendor pages it's on.

  ```
  2026-11-23T09:00:00Z CVE-2026-0001 critical apple
  2026-11-20T09:00:00Z CVE-2026-0002 - linux
  ```

  Each sync merges in the records it stored before writing the views, so a
  CVE scored later, often by CISA's ADP, moves to its new severity rather
  than counting twice, and a rejected CVE drops out. Entries older than 32
  days are dropped.
- **Built once.** A seed builds `mut/chart` from the snapshot. A bucket
  without one, such as one from before the charts, has it backfilled once
  from the records `deltaLog.json` lists as new, which are the CVEs
  published in its 30 days, and then every page is rewritten. A vendor page
  added later only counts CVEs stored after it; delete `mut/chart` to
  rebuild it.

## Vendor views and pages

`view/apple.html` and `view/android.html`, each with an Atom feed, list the
newest `-view` CVEs assigned by Apple's CNA (`apple`) and Android's
(`google_android`). Each CVE links the Apple security notes or Android
bulletins it cites, titled from the page itself ("About the security
content of iOS 27.2 and iPadOS 27.2", "Android Security Bulletin—November
2026"), which ties it to the OS release that fixed it. Android CVEs also
link the OSV entries that alias them.

`view/linux.html` and `view/microsoft.html` do the same for the Linux
kernel's CNA (`Linux`) and Microsoft's (`microsoft`), without mirrored
pages. The Linux kernel view shows only HIGH and CRITICAL CVEs: the CNA
assigns about 25 a day and leaves about 60% unscored (the rest are all
HIGH or CRITICAL), so a view of every one would cover about four days of
mostly unrated fixes. Its index still holds every record, so one scored by
a later update joins the view, which reads down the index in batches until
it's full. Microsoft scores every CVE and publishes in monthly batches,
about three quarters of them HIGH or CRITICAL, so its view shows them all.

`view/chrome.html` does the same for Chrome's CNA (`Chrome`), also
without mirrored pages and showing every CVE. It assigns a few hundred a
year, so 2,000 reach back years. Chrome's own severity is in
each description ("Chromium security severity: High"); the CVSS level
shown, when there is one, is usually CISA's ADP's.

`view/go.html` does the same for Go's CNA (`Go`), which assigns CVEs in
the standard library, `golang.org/x` modules and the toolchain (not
third-party modules, which GitHub's CNA mostly covers). It assigns a few
dozen a year, mostly without a CVSS score, so the view shows every one and
2,000 reach back many years.

`view/apache.html` does the same for the Apache Software Foundation's CNA
(`apache`), which covers all of its projects: httpd, Tomcat, Struts,
Kafka, ActiveMQ and the rest, not just the web server. It assigns several
hundred a year, often rated only in the description ("important",
"moderate") rather than with a CVSS score, so the view shows every one.

`view/openssl.html` does the same for OpenSSL's CNA (`openssl`), which
covers the OpenSSL library and tools only (BoringSSL's rare CVEs come
from Google's CNA). It assigns a dozen or so a year, each rated Low,
Moderate or High in its advisory and often without a CVSS score, so the
view shows every one and reaches back to its first.

`view/sqlite.html` and `view/nginx.html` are products rather than CNAs:
SQLite has none (MITRE assigns its CVEs among thousands of others) and
nginx's come from F5's, along with BIG-IP's. So their views pick records
by what they affect (`product.go`): an affected entry or CPE, the CNA's or
an ADP's, naming the product, or for a record whose CNA names nothing
("n/a", as in most of MITRE's), a description naming it with a version
("SQLite before 3.32.3", "nginx 0.8.36"). SQLite's matches the library,
its shell and extensions but not wrappers named for it (`sqlite3-ruby`);
nginx's matches F5's NGINX products (Open Source, Plus, njs, Unit, the
ingress controller and the rest) but not others' tools (`nginx-ui`, Nginx
Proxy Manager, Kubernetes's `ingress-nginx`). Matched against the
2026-11-02 snapshot, that's 78 SQLite CVEs and 160 nginx ones, so both
views show every one. A CVE in a product that bundles SQLite and names
only that product, such as Chrome's, isn't listed.

`view/postgresql.html` lists the CVEs from PostgreSQL's own CNA
(`PostgreSQL`): the server, libpq and its tools, a dozen or so a year
(159 in the 2026-11-02 snapshot), so the view shows every one. MySQL's come
from Oracle's CNA, in its quarterly Critical Patch Updates, and have no
view of their own.

`view/curl.html` lists the CVEs from curl's own CNA (`curl`): the curl
tool and libcurl, a dozen or two a year (90 in the 2026-11-02 snapshot),
each rated in curl's own advisory and often without a CVSS score, so the
view shows every one.

- **An index per vendor.** `deltaLog.json` doesn't say who assigned a CVE,
  so `mut/vendor/<name>` lists each vendor's records, newest
  `dateUpdated` first, up to 2,000. It's updated as records are stored,
  so the views aren't limited to `deltaLog.json`'s 30 days. A seed builds
  it from every record. A bucket without one, such as one synced before
  the vendor views, is backfilled once from the 30 days `deltaLog.json`
  covers.
- **Pages are mirrored raw** under `refs/<host><path>.html`. Only Apple
  note URLs (`support.apple.com/en-us/122716`, `/kb/HT213670`) and Android
  bulletin URLs (`source.android.com/docs/security/bulletin/…`; older URLs
  without `/docs/` map to the same key) are mirrored, so nothing a record
  cites can write anywhere else.
- **Refreshing.** A page is fetched again whenever a record citing it is
  stored, since vendors revise their notes as they add or update CVEs. It
  isn't written again if its sha256 matches featherd's ETag. A page a view
  shows that isn't mirrored yet is fetched then. A seed fetches no pages.
- **OSV Android** is mirrored entry for entry to `refs/osv/Android/`. Its
  entries are per Android bug (`ASB-A-…`, `PUB-A-…` for Pixel), not per
  bulletin, and CVE records don't name the bug, so `mut/osv/Android` keeps
  each entry's CVE aliases. The first run reads OSV's `all.zip` (one ~10 MB
  request). After that, every run, whether or not cvelistV5 moved,
  revalidates `modified_id.csv` with its ETag and fetches only the entries
  modified since. If more than 500 changed, it reads `all.zip` again.
- **Failures don't hold up the CVEs.** If a vendor site or OSV fails, the
  sync logs it, reports it in its summary line, and still commits. A page
  that's still missing is fetched by the next sync that shows it. OSV's
  state doesn't move, so the next run fetches those entries again.

## Known exploited (CISA KEV)

`view/kev.html` and `view/kev.xml` list the `-view` CVEs added most recently
to CISA's [Known Exploited Vulnerabilities
catalog](https://www.cisa.gov/known-exploited-vulnerabilities-catalog),
with the date added, CISA's due date, the required action, a ransomware tag
for known ransomware use, and the vendor links from the entry's notes.
Severity, assigner and the record's JSON come from the record in the bucket.

- **Fetched from both places it's published.** Every run, whether or not
  cvelistV5 moved:
  - `cisa.gov`'s JSON is revalidated with its ETag, so it's a 304 when
    unchanged.
  - [cisagov/kev-data](https://github.com/cisagov/kev-data) is read like
    cvelistV5: HEAD's commit from `info/refs`, and the file at that commit
    from raw.githubusercontent.com only when HEAD moved.
- **Each copy is mirrored raw** at its host and path under `refs/`, and
  stored only when its sha256 differs from featherd's ETag. A copy that
  doesn't parse as a catalog isn't stored.
- **The newest release wins.** `mut/kev` records each source's
  `dateReleased`, and the view is built from whichever is later (cisa.gov
  on a tie). So if either source is down or behind, the other carries the
  view. The same release arriving from the second source doesn't rewrite
  it.
- **When it's written.** On every sync where cvelistV5 moved (records may
  have gained a score), and on an up-to-date run when the newest release
  changed or `view/kev.xml` is missing.
- **Failures don't hold up the CVEs.** A source failing is logged and
  reported in the summary line (`KEV not fetched from …`); its state
  doesn't move, so the next run tries it again.
- **Its own Atom IDs.** Entries are `<cve.org URL>#kev`, dated by when the
  CVE was added to the catalog, so a reader subscribed to several feeds
  doesn't merge them with the record's entries.

## Limits

- `deltaLog.json` covers about 30 days. **A first sync without a seed**
  stores only the records changed in that time (about 29,000, one GitHub
  request each), not all 300,000+. Seed first instead.
- **A gap**: if a sync hasn't run for more than 30 days, the log no longer
  reaches back to `fetch_time`. cve-sync stores what the log has, moves on
  and reports the gap. To fill it, delete `mut/sync` and seed again.
- A record listed in a delta but missing at the commit is logged and
  skipped. cvelistV5 keeps rejected CVEs as records with
  `"state": "REJECTED"`, so nothing is deleted.
- Entries under `"error"` in a delta are counted, not fetched.

## Seeding from the midnight zip

Each of cvelistV5's hourly releases carries that day's
`*_all_CVEs_at_midnight.zip` (about 650 MB): a zip holding `cves.zip`,
which holds every record. `cve-sync -seed FILE` PUTs every record in it to
featherd, then writes `mut/sync` with `commit=seed` and a `fetch_time` an
hour before the newest record's `dateUpdated`. The next sync then applies
only the deltas after the snapshot, a few hours' worth, instead of 30 days.

```
make seed ──▶ api.github.com  releases/latest → the midnight zip's URL      (1 request)
          ──▶ github.com      download it to cache/, unless already there   (1 request)
          ──▶ featherd        PUT cves/…/CVE-….json for every record        (local)
          ──▶ featherd        PUT mut/sync  If-None-Match: *                 ← commit point
make sync ──▶ as above, from fetch_time
```

- The `fetch_time` comes from the records, not the zip's name, so any
  release's zip works, including the 0000Z one, which still carries the
  previous day's zip. The hour of margin covers skew between the clocks
  behind `dateUpdated` and `fetchTime`. Overlap only refetches a few records.
- **It refuses if `mut/sync` exists.** The zip's records are older than
  the ones a sync stored, so seeding over them would roll them back. To
  seed again, delete `mut/sync`. The sync after it catches up from the new
  snapshot.
- If a PUT fails, nothing is written to `mut/sync`, so running it again
  starts over. If a cve-sync writes `mut/sync` during the seed, the seed's
  `If-None-Match: *` fails and it says so.
- Only entries matching `cves/YYYY/NNNxxx/CVE-….json` are stored. The rest
  (`deltaLog.json`, `delta.json`) are counted and skipped.

## Try it

```sh
mkdir -p data && touch data/cve.sqlite3     # creates the cve bucket
FEATHERD_AUTH=none go run . --dir data &

cd examples/cve
make seed
# seed: downloading https://github.com/CVEProject/cvelistV5/releases/download/…_all_CVEs_at_midnight.zip.zip
# cve-sync: seed: 25000 of … records stored
# cve-sync: seeded … records (… other files skipped); the next sync applies deltas after …
make sync
# cve-sync: synced …: … deltas, … records stored, 0 missing, 0 upstream errors
make sync
# cve-sync: up to date at 8c0afd8e6690

curl -s http://127.0.0.1:8333/cve/cves/2024/3xxx/CVE-2024-3094.json
open http://127.0.0.1:8333/cve/view/index.html   # HIGH and CRITICAL; all.html for every CVE
```

| target      | does                                                                  |
| ----------- | --------------------------------------------------------------------- |
| `make seed` | download the latest midnight zip to `cache/` (once) and seed from it  |
| `make sync` | `cve-sync -once`                                                      |
| `make run`  | `cve-sync`, syncing every 15 minutes                                  |
| `make test` | `go test`                                                             |
| `make clean`| remove the binary and `cache/`                                        |

`RELEASE=cve_2026-11-02_0100Z` picks another release's zip, `PARALLEL`
sets `-parallel`, and `CACHE` the download directory. `FEATHERD`, `BUCKET`
and the AWS keys pass through the environment.

To try the sync without seeding or the full 30 days, start from a few hours
ago:

```sh
printf 'commit=seed\nfetch_time=%s\n' "$(date -u -v-4H +%FT%TZ)" |
  curl -T - http://127.0.0.1:8333/cve/mut/sync
go run . -once
# cve-sync: synced 8c0afd8e6690: 21 deltas, 108 records stored, 0 missing, 0 upstream errors
```

Without `-once` it syncs every `-interval` (default 15 min). cvelistV5
commits about hourly. `FEATHERD`, `BUCKET` (default `cve`),
`AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` work as for
[rss-reader](../rss-reader/README.md).

## Deploying

`deploy.conf` deploys it with [`../deploy.sh`](../deploy.sh) to the `cve`
bucket:

```sh
git push exe main
ssh featherd.exe.xyz bash -s -- cve < examples/deploy.sh
```

Each run checks for `mut/sync`. If it's missing, the run first does
`make seed` and then deletes the zip, so the server needs about 650 MB free
once. Every run then does `cve-sync -once`. The views are published at `:8000/cve/` (HIGH and
CRITICAL, with `:8000/cve/high.xml`; also at `:8000/cve/high.html`),
`:8000/cve/all.html` (with `:8000/cve/feed.xml`), `:8000/cve/apple.html`,
`:8000/cve/android.html`, `:8000/cve/linux.html`,
`:8000/cve/microsoft.html`, `:8000/cve/chrome.html`, `:8000/cve/go.html`, `:8000/cve/apache.html`, `:8000/cve/openssl.html`, `:8000/cve/sqlite.html`, `:8000/cve/nginx.html`, `:8000/cve/postgresql.html`, `:8000/cve/curl.html` and `:8000/cve/kev.html` (each with its `.xml`
feed), and `mut/sync` at
`:8000/cve/sync.txt`. The mirrored pages and KEV copies under `refs/` stay in the bucket;
they're not published. Because the seed happens inside the first run, the
deploy's first run takes a few minutes.

## Notes

- `go test` here builds featherd from the repository root and runs it with
  SigV4 on, against a fake GitHub. It covers a first sync, an up-to-date
  run, a failed record leaving the state alone, a record missing at the
  commit, a gap, and two syncers racing on `mut/sync`. For seeding, it
  covers a nested zip like the release's, the sync picking up after it,
  refusing a synced bucket, and a bad record leaving no state. For the
  view, it covers the page and feed's contents, order and escaping, reading
  past the last sync to fill the view, and writing a missing view once on
  an up-to-date run, including `all.html` for an older bucket. For the high view, it covers picking HIGH and
  CRITICAL (including unlabelled CVSS 2 scores), leaving out rejected
  ones, reading further back than the first view, the week's cutoff, an
  ADP score arriving in an update, and adding the view to an older bucket.
  For the vendor views, it covers the vendor pages and OSV entries
  mirrored and linked, refetching only the pages cited by changed records,
  OSV revalidation and incremental fetches, a vendor site failing without
  failing the sync, a seed building the indexes, and which URLs map to
  which keys. For KEV, it covers both copies mirrored, the view following
  whichever source released last, a 304 and an unmoved HEAD fetching
  nothing more, one source down without failing the sync, and a broken
  copy not being stored.
- `s3.go` is rss-reader's client without LIST, plus HEAD.
