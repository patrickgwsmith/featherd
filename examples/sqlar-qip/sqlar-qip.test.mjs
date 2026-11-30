// Tests for the list-objects and get-object components. Archives are built
// with node:sqlite, the sqlite3 shell when it's installed, and featherd's
// own schema.sql, then read back with the components and compared with
// what SQLite itself says.

import { test } from "node:test";
import assert from "node:assert/strict";
import { DatabaseSync } from "node:sqlite";
import { deflateSync } from "node:zlib";
import { execFileSync } from "node:child_process";
import { mkdtempSync, mkdirSync, readFileSync, writeFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { load, Rejection } from "../rss-reader-qip/qip.mjs";

const here = import.meta.dirname;
const list = await load(join(here, "build/list-objects.wasm"), {
  name: "list-objects",
  modes: ["Not_SQLite", "Unsupported", "Corrupt", "No_Archive", "Too_Large", "Not_UTF8"],
});
const get = await load(join(here, "build/get-object.wasm"), {
  name: "get-object",
  modes: ["Malformed_Form", "Not_SQLite", "Unsupported", "Corrupt", "No_Archive", "Too_Large", "No_Such_Key", "Bad_Zlib"],
});

const BOUNDARY = "uuid-00000000-0000-0000-0000-000000000000";

// form builds get-object's input the way qipx -F does.
function form(fields) {
  const chunks = [];
  for (const [name, value, filename] of fields) {
    let header = `--${BOUNDARY}\r\nContent-Disposition: form-data; name="${name}"`;
    if (filename) header += `; filename="${filename}"\r\nContent-Type: application/octet-stream`;
    chunks.push(Buffer.from(`${header}\r\n\r\n`), Buffer.from(value), Buffer.from("\r\n"));
  }
  chunks.push(Buffer.from(`--${BOUNDARY}--\r\n`));
  return Buffer.concat(chunks);
}

const getObject = (file, key) => get.render(form([["key", key], ["archive", file, "archive.sqlite3"]])).body;

function rejects(fn, mode) {
  assert.throws(fn, (err) => err instanceof Rejection && err.mode === mode, `expected ${mode}`);
}

const tmp = mkdtempSync(join(tmpdir(), "sqlar-qip-"));
process.on("exit", () => rmSync(tmp, { recursive: true, force: true }));
let n = 0;

const SQLAR = "CREATE TABLE sqlar(name TEXT PRIMARY KEY, mode INT, mtime INT, sz INT, data BLOB)";

// archive builds a database from rows of [name, data, {mode, mtime,
// compress}], storing data compressed the way sqlite3 -A does: only when
// that makes it smaller.
function archive(rows, { pageSize = 4096, schema = SQLAR, setup = [] } = {}) {
  const path = join(tmp, `a${n++}.sqlite3`);
  const db = new DatabaseSync(path);
  db.exec(`PRAGMA page_size = ${pageSize}`);
  db.exec(schema);
  for (const sql of setup) db.exec(sql);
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

// expected lists an archive with SQLite, as list-objects should.
function expected(file) {
  const path = join(tmp, `e${n++}.sqlite3`);
  writeFileSync(path, file);
  const db = new DatabaseSync(path, { readOnly: true });
  const rows = db.prepare("SELECT name, sz, mtime FROM sqlar WHERE mode & 61440 = 32768 ORDER BY name").all();
  db.close();
  const esc = (s) => s.replace(/[\\\t\n\r]/g, (c) => ({ "\\": "\\\\", "\t": "\\t", "\n": "\\n", "\r": "\\r" })[c]);
  return "name\tsize\tmtime\n" + rows.map((r) => `${esc(r.name)}\t${r.sz}\t${r.mtime}\n`).join("");
}

const listing = (file) => list.render(file).body.toString();

test("a small archive", () => {
  const file = archive([
    ["index.html", "<p>hello</p>"],
    ["css/site.css", "p { color: teal }"],
    ["css", null, { mode: 0o40755 }],
    ["latest", "index.html", { mode: 0o120777 }],
    ["big.txt", "compress me ".repeat(5000)],
    ["empty", ""],
  ]);
  assert.equal(listing(file),
    "name\tsize\tmtime\n" +
    "big.txt\t60000\t1793000000\n" +
    "css/site.css\t17\t1793000000\n" +
    "empty\t0\t1793000000\n" +
    "index.html\t12\t1793000000\n");
  assert.equal(getObject(file, "index.html").toString(), "<p>hello</p>");
  assert.equal(getObject(file, "big.txt").toString(), "compress me ".repeat(5000));
  assert.equal(getObject(file, "empty").length, 0);
  // Directories and symlinks aren't objects, as in featherd.
  rejects(() => getObject(file, "css"), "No_Such_Key");
  rejects(() => getObject(file, "latest"), "No_Such_Key");
  rejects(() => getObject(file, "missing"), "No_Such_Key");
  rejects(() => getObject(file, "index.htm"), "No_Such_Key");
  rejects(() => getObject(file, "index.html "), "No_Such_Key");
});

test("deep b-trees, overflow pages and long keys", () => {
  // 1 KiB pages, thousands of rows and keys up to 3,000 bytes make interior
  // pages several levels deep and spill index cells to overflow pages.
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
  const file = archive(rows, { pageSize: 1024 });
  assert.equal(listing(file), expected(file));
  for (const i of [0, 1, 97, 194, 50, 150, 333, 1999, 3999]) {
    assert.deepEqual(getObject(file, rows[i][0]), rows[i][1], `row ${i}`);
  }
});

test("names that need escaping or sort by bytes", () => {
  const names = ["tab\there", "line\nfeed", "cr\rhere", "back\\slash", "Zebra", "apple", "é", "e", "日本", "~"];
  const file = archive(names.map((name) => [name, name]));
  assert.equal(listing(file), expected(file));
  assert.ok(listing(file).includes("tab\\there\t"));
  for (const name of names) assert.equal(getObject(file, name).toString(), name);
});

test("every page size", () => {
  for (const pageSize of [512, 4096, 65536]) {
    const rows = Array.from({ length: 300 }, (_, i) => [`f${i}`, `${i} `.repeat(i * 10)]);
    const file = archive(rows, { pageSize });
    assert.equal(listing(file), expected(file), `page size ${pageSize}`);
    assert.equal(getObject(file, "f299").toString(), "299 ".repeat(2990));
  }
});

test("a featherd bucket", () => {
  // featherd's schema adds content_meta and its triggers, and stores data
  // uncompressed.
  const schema = readFileSync(join(here, "../../schema.sql"), "utf8");
  const file = archive([["a.json", '{"a":1}', { compress: false }], ["b/c.txt", "c".repeat(9000), { compress: false }]], { schema });
  assert.equal(listing(file), expected(file));
  assert.equal(getObject(file, "b/c.txt").toString(), "c".repeat(9000));
});

test("an archive made by the sqlite3 shell", (t) => {
  try {
    execFileSync("sqlite3", ["-version"]);
  } catch {
    t.skip("sqlite3 isn't installed");
    return;
  }
  const dir = join(tmp, "site");
  mkdirSync(join(dir, "css"), { recursive: true });
  writeFileSync(join(dir, "index.html"), "<p>hello</p>\n");
  writeFileSync(join(dir, "css/site.css"), "p { color: teal }\n".repeat(100));
  const random = Buffer.alloc(100000);
  for (let i = 0; i < random.length; i++) random[i] = (i * 2654435761) >>> 24;
  writeFileSync(join(dir, "random.bin"), random);
  const path = join(tmp, "shell.sqlite3");
  execFileSync("sqlite3", [path, "-A", "-c", "index.html", "css", "random.bin"], { cwd: dir });
  const file = readFileSync(path);
  assert.equal(listing(file), expected(file));
  assert.equal(getObject(file, "css/site.css").toString(), "p { color: teal }\n".repeat(100));
  assert.deepEqual(getObject(file, "random.bin"), random);
  rejects(() => getObject(file, "css"), "No_Such_Key");
});

test("rejections", () => {
  const file = archive([["a", "a"]]);
  rejects(() => list.render(Buffer.from("not a database")), "Not_SQLite");
  rejects(() => list.render(Buffer.alloc(0)), "No_Archive");
  const other = join(tmp, "other.sqlite3");
  new DatabaseSync(other).exec("CREATE TABLE t(x)");
  rejects(() => list.render(readFileSync(other)), "No_Archive");
  rejects(() => list.render(archive([], { schema: SQLAR + " WITHOUT ROWID" })), "Unsupported");
  rejects(() => list.render(file.subarray(0, file.length - 100)), "Corrupt");
  rejects(() => list.render(archive([[Buffer.from([0xff, 0xfe]), "x"]])), "Not_UTF8");

  rejects(() => get.render(Buffer.from("key=a")), "Malformed_Form");
  rejects(() => get.render(form([["key", "a"]])), "Malformed_Form");
  rejects(() => get.render(form([["archive", file]])), "Malformed_Form");
  rejects(() => get.render(form([["key", ""], ["archive", file]])), "Malformed_Form");
  rejects(() => get.render(form([["key", "a"], ["key", "a"], ["archive", file]])), "Malformed_Form");
  rejects(() => get.render(form([["key", "a"], ["archive", file], ["prefix", "x"]])), "Malformed_Form");
  assert.equal(get.render(form([["archive", file], ["key", "a"]])).body.toString(), "a");

  // Data shorter than sz is zlib, so garbage there is Bad_Zlib.
  const bad = join(tmp, "bad.sqlite3");
  const db = new DatabaseSync(bad);
  db.exec(SQLAR);
  db.prepare("INSERT INTO sqlar VALUES ('z', 33188, 0, 100, ?)").run(Buffer.from("not zlib at all"));
  db.prepare("INSERT INTO sqlar VALUES ('short', 33188, 0, 1000, ?)").run(deflateSync(Buffer.alloc(999)));
  db.close();
  rejects(() => getObject(readFileSync(bad), "z"), "Bad_Zlib");
  rejects(() => getObject(readFileSync(bad), "short"), "Bad_Zlib");
});

test("corrupt files are rejected, not trapped", () => {
  // Overwrite random bytes after the header and check each component
  // either answers or rejects. A trap would be a bug.
  const rows = Array.from({ length: 400 }, (_, i) => [`dir/${i}`, `${i}-`.repeat(i * 3)]);
  rows.push(["long/" + "y".repeat(3000), "z".repeat(5000)]);
  const file = archive(rows, { pageSize: 1024 });
  let seed = 7;
  const rand = (k) => (seed = (seed * 1103515245 + 12345) % 2147483648) % k;
  for (let round = 0; round < 400; round++) {
    const copy = Buffer.from(file);
    for (let k = 1 + rand(8); k > 0; k--) copy[100 + rand(copy.length - 100)] = rand(256);
    for (const fn of [() => list.render(copy), () => getObject(copy, "dir/399"), () => getObject(copy, rows.at(-1)[0])]) {
      try {
        fn();
      } catch (err) {
        if (!(err instanceof Rejection)) throw err;
      }
    }
  }
});
