// Tests for browse.wasm and SqlarArchive, the part of sqlar-browser.js
// without a UI. A fake fetch answers range requests from an archive in
// memory and counts them, and the results are compared with SQLite's.

import { test } from "node:test";
import assert from "node:assert/strict";
import { DatabaseSync } from "node:sqlite";
import { deflateSync } from "node:zlib";
import { execFileSync } from "node:child_process";
import { mkdtempSync, mkdirSync, readFileSync, writeFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { SqlarArchive, SqlarError } from "./sqlar-browser.js";

const here = import.meta.dirname;
const wasm = await WebAssembly.compile(readFileSync(join(here, "build/browse.wasm")));

const tmp = mkdtempSync(join(tmpdir(), "sqlar-browser-"));
process.on("exit", () => rmSync(tmp, { recursive: true, force: true }));
let n = 0;

const SQLAR = "CREATE TABLE sqlar(name TEXT PRIMARY KEY, mode INT, mtime INT, sz INT, data BLOB)";

// archive builds a database from rows of [name, data, {mode, mtime,
// compress}], compressing as sqlite3 -A does: only when it's smaller.
function archive(rows, { pageSize = 4096, schema = SQLAR } = {}) {
  const path = join(tmp, `a${n++}.sqlite3`);
  const db = new DatabaseSync(path);
  db.exec(`PRAGMA page_size = ${pageSize}`);
  db.exec(schema);
  const insert = db.prepare("INSERT INTO sqlar VALUES (?, ?, ?, ?, ?)");
  db.exec("BEGIN");
  for (const [name, data, { mode = 0o100644, mtime = 1793000000, compress = true } = {}] of rows) {
    const raw = data === null ? null : Buffer.from(data);
    let stored = raw;
    if (raw && compress) {
      const z = deflateSync(raw);
      if (z.length < raw.length) stored = z;
    }
    insert.run(name, mode, mtime, raw ? raw.length : 0, stored);
  }
  db.exec("COMMIT");
  db.close();
  return readFileSync(path);
}

// sql runs a query on an archive with SQLite itself.
function sql(file, query) {
  const path = join(tmp, `e${n++}.sqlite3`);
  writeFileSync(path, file);
  const db = new DatabaseSync(path, { readOnly: true });
  const rows = db.prepare(query).all();
  db.close();
  return rows;
}

// server is a fetch that serves file by range, as a static host does.
function server(file, { ranges = true, etag = () => '"v1"' } = {}) {
  const fetch = async (url, { headers } = {}) => {
    fetch.log.push(headers.Range);
    const head = { ETag: etag() };
    const m = /^bytes=(\d+)-(\d+)$/.exec(headers.Range);
    if (!ranges) return new Response(file, { status: 200, headers: head });
    const from = Number(m[1]);
    const to = Math.min(Number(m[2]), file.length - 1);
    if (from > to) return new Response(null, { status: 416, headers: head });
    assert.equal(from % 4096, 0, "ranges start on a block");
    return new Response(file.subarray(from, to + 1), { status: 206, headers: { ...head, "Content-Range": `bytes ${from}-${to}/${file.length}` } });
  };
  fetch.log = [];
  return fetch;
}

const open = (file, options = {}) => SqlarArchive.open("http://example/a.sqlite3", { wasm, fetch: server(file), ...options });

async function fails(promise, status) {
  await assert.rejects(promise, (err) => err instanceof SqlarError && err.status === status, `expected ${status}`);
}

// deep is 4,000 rows on 1 KiB pages, with some long keys and big objects:
// both b-trees are four levels deep and their cells spill to overflow pages.
function deep() {
  const rows = [];
  let seed = 1;
  const rand = () => (seed = (seed * 1103515245 + 12345) % 2147483648) / 2147483648;
  for (let i = 0; i < 4000; i++) {
    const len = i % 97 === 0 ? 1000 + Math.floor(rand() * 2000) : 1 + Math.floor(rand() * 40);
    const name = `k/${i.toString(36)}/` + "x".repeat(len);
    const size = i % 50 === 0 ? 20000 + Math.floor(rand() * 30000) : Math.floor(rand() * 300);
    const data = Buffer.alloc(size);
    for (let j = 0; j < size; j++) data[j] = i % 3 === 0 ? j % 7 : Math.floor(rand() * 256);
    rows.push([name, data, { mtime: 1700000000 + i }]);
  }
  return rows;
}

// bucket is like a featherd bucket: 4 KiB pages and objects of a few KiB,
// so most of the file is overflow pages holding data.
function bucket() {
  let seed = 3;
  const rand = () => (seed = (seed * 1103515245 + 12345) % 2147483648) / 2147483648;
  return Array.from({ length: 2000 }, (_, i) => {
    const data = Buffer.alloc(2000 + Math.floor(rand() * 9000));
    for (let j = 0; j < data.length; j += 7) data[j] = Math.floor(rand() * 256);
    return [`CVE/2026/${Math.floor(rand() * 1e6)}-${i}.json`, data, { compress: false, mtime: 1700000000 + i }];
  });
}

test("names come from a small part of the file", async () => {
  const rows = bucket();
  const file = archive(rows);
  const fetch = server(file);
  const a = await open(file, { fetch });
  assert.equal(a.size, file.length);
  const names = await a.names();
  assert.deepEqual(names.map((e) => e.name), sql(file, "SELECT name FROM sqlar ORDER BY name").map((r) => r.name));
  assert.ok(names.every((e) => e.size === -1));
  // The first 256 KiB, then the rest of the index's pages in one pass.
  assert.ok(a.bytes < file.length / 8, `fetched ${a.bytes} of ${file.length}`);
  assert.ok(!a.complete);

  for (const i of [0, 1, 500, 1999]) {
    const before = [a.requests, a.bytes];
    const stat = await a.stat(rows[i][0]);
    assert.deepEqual(stat, { size: rows[i][1].length, mtime: 1700000000 + i, stored: stat.stored });
    assert.ok(stat.stored > stat.size && stat.stored < stat.size + 100);
    assert.deepEqual(Buffer.from(await a.get(rows[i][0])), rows[i][1], `row ${i}`);
    assert.ok(a.requests - before[0] <= 5, `row ${i} took ${a.requests - before[0]} requests`);
  }
});

test("deep b-trees, overflow pages and long keys", async () => {
  const rows = deep();
  const file = archive(rows, { pageSize: 1024 });
  const a = await open(file, { prefetch: 4096 });
  assert.deepEqual((await a.names()).map((e) => e.name), sql(file, "SELECT name FROM sqlar ORDER BY name").map((r) => r.name));
  for (const i of [0, 1, 97, 194, 50, 150, 333, 1999, 3999]) {
    assert.deepEqual(Buffer.from(await a.get(rows[i][0])), rows[i][1], `row ${i}`);
  }
});

test("list has sizes and matches SQLite", async () => {
  const file = archive(deep(), { pageSize: 1024 });
  const a = await open(file);
  const want = sql(file, "SELECT name, sz, mtime FROM sqlar WHERE mode & 61440 = 32768 ORDER BY name");
  assert.deepEqual((await a.list()).map((e) => [e.name, e.size, e.mtime]), want.map((r) => [r.name, r.sz, r.mtime]));
});

test("a file that arrives whole needs no more requests", async () => {
  const file = archive([["a.txt", "a"], ["b/c.txt", "c".repeat(9000)]]);
  const fetch = server(file);
  const a = await open(file, { fetch });
  assert.ok(a.complete);
  assert.deepEqual((await a.list()).map((e) => [e.name, e.size]), [["a.txt", 1], ["b/c.txt", 9000]]);
  assert.equal(lossy(await a.get("b/c.txt")), "c".repeat(9000));
  assert.deepEqual(fetch.log, ["bytes=0-262143"]);
});

const lossy = (b) => Buffer.from(b).toString();

test("every page size", async () => {
  for (const pageSize of [512, 4096, 65536]) {
    const rows = Array.from({ length: 300 }, (_, i) => [`f${i}`, `${i} `.repeat(i * 10), { compress: i % 2 === 0 }]);
    const file = archive(rows, { pageSize });
    const a = await open(file, { prefetch: 4096 });
    assert.deepEqual((await a.names()).map((e) => e.name), rows.map((r) => r[0]).sort(), `page size ${pageSize}`);
    for (const i of [0, 1, 150, 298, 299]) assert.equal(lossy(await a.get(`f${i}`)), `${i} `.repeat(i * 10));
  }
});

test("a large object in a featherd bucket takes a few requests", async () => {
  const schema = readFileSync(join(here, "../../schema.sql"), "utf8");
  const big = Buffer.alloc(5 << 20);
  for (let i = 0; i < big.length; i++) big[i] = (i * 2654435761) >>> 24;
  const rows = Array.from({ length: 200 }, (_, i) => [`small/${i}.json`, `{"i":${i}}`, { compress: false }]);
  rows.splice(100, 0, ["fonts/big.ttf", big, { compress: false }]);
  const file = archive(rows, { schema });
  const fetch = server(file);
  const a = await open(file, { fetch, prefetch: 4096 });
  await a.names();
  const before = a.requests;
  assert.equal((await a.stat("fonts/big.ttf")).size, big.length);
  assert.ok(a.bytes < 200000, "stat doesn't read the object");
  assert.deepEqual(Buffer.from(await a.get("fonts/big.ttf")), big);
  // Its overflow pages are in a row, so each pass asks for 8 times more.
  assert.ok(a.requests - before <= 8, `took ${a.requests - before} requests: ${fetch.log.slice(before)}`);
  assert.equal(lossy(await a.get("small/7.json")), '{"i":7}');
});

test("an archive made by the sqlite3 shell", async (t) => {
  try {
    execFileSync("sqlite3", ["-version"]);
  } catch {
    t.skip("sqlite3 isn't installed");
    return;
  }
  const dir = join(tmp, "site");
  mkdirSync(join(dir, "css"), { recursive: true });
  writeFileSync(join(dir, "index.html"), "<p>hello</p>\n");
  writeFileSync(join(dir, "css/site.css"), "p { color: teal }\n".repeat(20000));
  const path = join(tmp, "shell.sqlite3");
  execFileSync("sqlite3", [path, "-A", "-c", "index.html", "css"], { cwd: dir });
  const file = readFileSync(path);
  const a = await open(file, { prefetch: 4096 });
  // The index alone can't tell a directory from a file. list and get can.
  assert.deepEqual((await a.names()).map((e) => e.name), ["css", "css/site.css", "index.html"]);
  assert.deepEqual((await a.list()).map((e) => [e.name, e.size]), [["css/site.css", 360000], ["index.html", 13]]);
  assert.equal(lossy(await a.get("css/site.css")), "p { color: teal }\n".repeat(20000));
  await fails(a.get("css"), "No_Such_Key");
  await fails(a.stat("css"), "No_Such_Key");
  await fails(a.get("missing"), "No_Such_Key");
  await fails(a.get(""), "No_Such_Key");
});

test("what isn't an archive", async () => {
  await fails(open(Buffer.from("not a database, but long enough to have a header".repeat(4))).then((a) => a.names()), "Not_SQLite");
  await fails(open(Buffer.alloc(0)).then((a) => a.names()), "No_Archive");
  const other = join(tmp, "other.sqlite3");
  new DatabaseSync(other).exec("CREATE TABLE t(x)");
  await fails(open(readFileSync(other)).then((a) => a.names()), "No_Archive");
  await fails(open(archive([], { schema: SQLAR + " WITHOUT ROWID" })).then((a) => a.names()), "Unsupported");
  const file = archive(deep(), { pageSize: 1024 });
  await fails(open(file.subarray(0, file.length - 100)).then((a) => a.names()), "Corrupt");
});

test("a server that ignores Range", async () => {
  const file = archive(deep(), { pageSize: 1024 });
  const fetch = server(file, { ranges: false });
  const a = await open(file, { fetch });
  assert.ok(a.complete);
  assert.equal((await a.list()).length, 4000);
  assert.equal(fetch.log.length, 1);
});

test("an archive that changes while it's read", async () => {
  const file = archive(deep(), { pageSize: 1024 });
  let version = 1;
  const a = await open(file, { fetch: server(file, { etag: () => `"v${version}"` }), prefetch: 4096 });
  version = 2;
  await fails(a.names(), "Changed");
});

test("calls take turns, and a signal stops one", async () => {
  const rows = deep();
  const file = archive(rows, { pageSize: 1024 });
  const a = await open(file, { prefetch: 4096 });
  const stop = new AbortController();
  const stopped = a.get(rows[50][0], { signal: stop.signal });
  stop.abort();
  const [names, one, two] = await Promise.all([a.names(), a.get(rows[100][0]), a.get(rows[150][0]), assert.rejects(stopped, { name: "AbortError" })]);
  assert.equal(names.length, 4000);
  assert.deepEqual(Buffer.from(one), rows[100][1]);
  assert.deepEqual(Buffer.from(two), rows[150][1]);
});

test("a damaged archive is an error, not a trap or a loop", async () => {
  const rows = deep().slice(0, 600);
  const good = archive(rows, { pageSize: 1024 });
  let seed = 7;
  const rand = (k) => (seed = (seed * 1103515245 + 12345) % 2147483648) % k;
  const rounds = Number(process.env.FUZZ ?? 200);
  for (let round = 0; round < rounds; round++) {
    const file = Buffer.from(good);
    for (let i = 0; i < 1 + rand(8); i++) {
      // Mostly in the first pages, where the schema and the roots are.
      const at = rand(3) === 0 ? rand(file.length) : rand(8192);
      file[at] = rand(256);
    }
    const a = await open(file, { prefetch: 4096 }).catch((err) => err);
    if (a instanceof SqlarError) continue;
    assert.ok(a instanceof SqlarArchive, `round ${round}: ${a}`);
    for (const call of [() => a.names(), () => a.list(), () => a.stat(rows[rand(600)][0]), () => a.get(rows[rand(600)][0]), () => a.get(rows[50][0])]) {
      try {
        await call();
      } catch (err) {
        assert.ok(err instanceof SqlarError, `round ${round}: ${err.stack}`);
      }
    }
  }
});
