# Reading SQLite Archives with QIP

Every featherd bucket is a [SQLite Archive](https://sqlite.org/sqlar.html)
(see [`sqlar`](../sqlar)). This example reads one without SQLite or
featherd, using two [QIP](https://qip.dev) components written in Odin.
Each one takes the whole database file as its input:

| component | input | output |
| --- | --- | --- |
| `list-objects` | `application/vnd.sqlite3` | `text/tab-separated-values`: `name`, `size`, `mtime` |
| `get-object` | `multipart/form-data` with `key` and `archive` | `application/octet-stream`: the object's bytes |

They answer the way featherd does. Only regular files are objects, so
directory and symlink entries are left out of the listing and are
`No_Such_Key` to `get-object`. The listing is sorted by name in byte order.
An entry that `sqlite3 -A` stored zlib-compressed is inflated.

```sh
cd examples/sqlar-qip
make            # builds build/*.wasm

npx @qip.dev/qipx run -i ../../data/site.sqlite3 build/list-objects.wasm
# name	size	mtime
# css/site.css	18	1793000000
# index.html	52	1793000000

npx @qip.dev/qipx run -F key=index.html -F archive=@../../data/site.sqlite3 \
  build/get-object.wasm
# <link rel=stylesheet href=css/site.css><p>hello</p>
```

## How they read the file

`components/sqlite` reads the [file format](https://sqlite.org/fileformat2.html)
directly. It checks the header, then reads the schema on page 1 for the
`sqlar` table and the index SQLite creates for its `name TEXT PRIMARY KEY`.

- **`list-objects`** walks that index in order, so the names come out
  sorted. For each name it looks up the row by rowid and reads `mode`,
  `mtime` and `sz`, but not `data`. `size` is `sz`, the uncompressed size.
- **`get-object`** searches the index for the key, looks up the row, puts
  the row back together from its overflow pages, and returns `data`. If
  `data` is shorter than `sz`, the row is zlib-compressed, and it's
  inflated to exactly `sz` bytes, with the Adler-32 checksum verified.
  `components/zlib/inflate.odin` is the decoder, a port of zlib's
  `puff.c`.
- **Why a form:** uniforms are numbers only, so the key can't be one. QIP's
  canonical form, with the boundary `uuid-00000000-0000-0000-0000-000000000000`,
  is what `qipx -F` builds. The fields can come in either order, and an
  unknown, repeated or missing field is `Malformed_Form`.
- **In the listing,** a tab, line feed, carriage return or backslash in a
  name is written as `\t`, `\n`, `\r` or `\\`. A name that isn't UTF-8 is a
  rejection (`Not_UTF8`), because the output is text.

As in the [rss-reader components](../rss-reader-qip), nothing allocates and
every buffer is a fixed global. Neither component recurses: the b-tree
walk uses its own stack of at most 32 pages. Every page number, offset and
length from the file is checked before it's used, and a walk never visits
more pages than the file has. A corrupt file gets a rejection
(`Corrupt`), with its offset in the input, not a trap.

## Browsing an archive in the browser

`sqlar-browser.js` is one file that defines a custom element. It lists an
archive's keys beside the selected object, from a static `.sqlite3` file,
with no server code and without downloading the whole file:

```html
<script type="module" src="sqlar-browser.js"></script>
<sqlar-browser src="cve.sqlite3" wasm="build/browse.wasm"></sqlar-browser>
```

```sh
make serve ARCHIVES=../../data    # a .sqlite3 file, or a directory of them
# http://127.0.0.1:8080/
```

`serve.mjs` is a static server that answers HTTP range requests, and
`index.html` is a page around the element. `?src=` picks the archive and
the fragment picks the object, so a view can be linked to. `DELAY=50` adds
50 ms to each response, to stand in for a network.

It works by fetching only the pages a read needs:

- **`build/browse.wasm`** is the same SQLite reader, built so the file can
  be partly loaded. Its memory grows to the file's size, and the element
  copies each fetched range to its own offset there, setting a bit for each
  4 KiB block that has arrived. So the instance's memory is the cache.
  It's committed, so a deploy can serve it without the Odin compiler; run
  `make` after changing `components/browse`, `sqlite` or `zlib` to rebuild
  it.
- **A read that reaches a block that isn't loaded** answers `Incomplete`,
  and leaves a bitmap of the blocks it wants. The element fetches them, up
  to six ranges at a time, and calls again. The file doesn't change, so
  each pass gets further.
- **The names come first,** from the first 256 KiB and then the rest of the
  PRIMARY KEY index. A walk skips a page that's missing and carries on, so
  one pass asks for every missing page of a level. On a 13 MiB archive of
  2,000 objects that was 18 requests and 330 KiB.
- **Sizes and dates** are in the table's rows, on pages all over the file,
  so they're read as each object is opened. When the first fetch gets the
  whole file, they're listed straight away.
- **An object** takes a pass for each b-tree level that isn't cached yet,
  then its overflow pages. Those are usually in a row, so a read that finds
  one missing asks for the next 16 too, or 8 times as many as it has just
  followed in a row. A 5 MiB object took 8 requests or fewer.
- **Objects over 1 MiB** wait for a click. Text is shown as text, never as
  markup, images in an `<img>`, and anything else as a hex dump, each with
  a download link.

The server must answer range requests, and send an `ETag` or
`Last-Modified` header: if either changes between requests, the element
starts again once rather than mix two versions of the file. A server that
ignores `Range` still works, by sending everything. From another origin it
also needs CORS headers that expose `Content-Range` and `ETag`. Publish a
snapshot (`.backup`, below), not a file featherd is writing to, and only a
bucket whose every object is meant to be public.

`browse.wasm` isn't a QIP Content component: its memory grows, and its
`list`, `stat` and `get` exports answer `Incomplete`. `SqlarArchive`, in the
same file, is the element's reader without the UI, and runs in Node.

## Limits

- **In the browser:** archives up to 1 GiB and objects up to 256 MiB. The
  list draws 2,000 keys at a time, and the filter narrows a longer one.
  The limits below are the two QIP components'.

- **Size:** inputs up to 64 MiB. `get-object` returns objects up to 64 MiB,
  and keys up to 64 KiB (featherd's are at most 1,024 bytes). The listing
  can be up to 16 MiB, or roughly 200,000 objects. Because both
  components keep every buffer at its full size, `list-objects` declares
  82 MiB of memory and `get-object` 193 MiB.
- **Speed:** on a 40 MiB archive of 20,000 objects, listing takes about
  50 ms in Node, fetching a small object about 80 ms, and most of that is
  finding the end of the form part. A 12 MiB compressed object took 40 ms.
- **Schema:** the `sqlar` table must have its usual columns in their usual
  order, as `sqlite3 -A` and featherd's `schema.sql` create it. A
  `WITHOUT ROWID` table, or one without the `name` PRIMARY KEY index, is
  `Unsupported`, and so is a database whose text is UTF-16.
- **featherd's metadata:** `content_meta` isn't read, so there are no
  content types or ETags.
- **A consistent file:** featherd buckets use a rollback journal, not WAL,
  so the `.sqlite3` file holds every committed write. Copy the file
  while nothing is writing to it, or make a snapshot with
  `sqlite3 bucket.sqlite3 ".backup copy.sqlite3"`. A file copied in the
  middle of a write may be rejected as `Corrupt`, or may show some of that
  write's changes. If another tool has switched a file to WAL, writes still
  in its `-wal` file aren't seen.

## Tests

`make test` builds the components and runs `node --test`. It needs Node 22.5
or later for `node:sqlite`. The tests build archives with `node:sqlite`,
with featherd's `schema.sql`, and with `sqlite3 -A` when the shell is
installed, then compare `list-objects` with SQLite's own
`SELECT … ORDER BY name`:

- 4,000 rows on 1 KiB pages, with some keys up to 3,000 bytes long. Both
  b-trees are four levels deep, and their cells spill to overflow pages.
- Page sizes of 512, 4,096 and 65,536 bytes, names that need escaping, and
  byte-order sorting of names such as `Zebra`, `apple`, `é` and `日本`.
- Each rejection, including bad zlib data, and a fuzz test that overwrites
  random bytes of an archive 400 times. Each component must answer or
  reject. A trap fails the test. It also passed with 20,000 rounds.

`sqlar-browser.test.mjs` tests `browse.wasm` through `SqlarArchive`, with a
fake `fetch` that serves ranges of an archive and counts them. It compares
names, sizes and objects with SQLite's, on the same deep trees and page
sizes, and checks how little is fetched, a server that ignores `Range`, and
a file that changes between requests. Its fuzz test damages an archive 200
times: every call must return or fail with a status, never trap or loop.
It also passed with 4,000 rounds. The element's UI has no automated test.

`make comply` checks the two QIP components with `qipx comply`.
