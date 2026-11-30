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
  `components/get-object/inflate.odin` is the decoder, a port of zlib's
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

## Limits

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

`make comply` checks both components with `qipx comply`.
