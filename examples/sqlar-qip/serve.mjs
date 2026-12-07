// A static server for trying <sqlar-browser> locally. It answers HTTP range
// requests, which Python's http.server doesn't.
//
//   node serve.mjs [--port 8080] [--delay 50] [ARCHIVE.sqlite3 | DIR]...
//
// It serves this directory, and each archive at /data/<its file name>,
// with a listing at /data/index.json for index.html's menu. --delay adds
// that many milliseconds to every response, to stand in for a network.

import { createServer } from "node:http";
import { createReadStream } from "node:fs";
import { readdir, stat } from "node:fs/promises";
import { basename, extname, join, normalize, sep } from "node:path";
import { parseArgs } from "node:util";

const { values, positionals } = parseArgs({
  options: { port: { type: "string", default: "8080" }, delay: { type: "string", default: "0" } },
  allowPositionals: true,
});
const here = import.meta.dirname;
const delay = Number(values.delay);

// The archives, by the name they're served under.
const archives = new Map();
for (const path of positionals.length ? positionals : [join(here, "../../data")]) {
  const info = await stat(path).catch(() => null);
  if (info?.isDirectory()) {
    for (const name of await readdir(path)) {
      if (name.endsWith(".sqlite3")) archives.set(name, join(path, name));
    }
  } else if (info) {
    archives.set(basename(path), path);
  } else if (positionals.length) {
    console.error(`${path}: no such file`);
    process.exit(1);
  }
}

const TYPES = { ".html": "text/html; charset=utf-8", ".js": "text/javascript", ".mjs": "text/javascript", ".wasm": "application/wasm", ".json": "application/json", ".sqlite3": "application/vnd.sqlite3" };

function resolve(pathname) {
  if (pathname.startsWith("/data/")) return archives.get(decodeURIComponent(pathname.slice(6))) ?? null;
  const path = normalize(join(here, decodeURIComponent(pathname === "/" ? "/index.html" : pathname)));
  return path.startsWith(here + sep) ? path : null;
}

const server = createServer(async (req, res) => {
  if (delay) await new Promise((r) => setTimeout(r, delay));
  const { pathname } = new URL(req.url, "http://localhost");
  if (pathname === "/data/index.json") {
    res.writeHead(200, { "Content-Type": TYPES[".json"], "Cache-Control": "no-store" });
    res.end(JSON.stringify([...archives.keys()].sort()));
    return;
  }
  const path = resolve(pathname);
  const info = path && (await stat(path).catch(() => null));
  if (!info?.isFile() || (req.method !== "GET" && req.method !== "HEAD")) {
    res.writeHead(404, { "Content-Type": "text/plain" });
    res.end("not found\n");
    return;
  }
  const headers = {
    "Content-Type": TYPES[extname(path)] ?? "application/octet-stream",
    "Accept-Ranges": "bytes",
    ETag: `"${info.size.toString(36)}-${Math.floor(info.mtimeMs).toString(36)}"`,
    "Cache-Control": "no-cache",
  };
  let from = 0;
  let to = info.size - 1;
  let status = 200;
  const range = /^bytes=(\d+)-(\d*)$/.exec(req.headers.range ?? "");
  if (range) {
    from = Number(range[1]);
    if (range[2]) to = Math.min(Number(range[2]), to);
    if (from > to) {
      res.writeHead(416, { ...headers, "Content-Range": `bytes */${info.size}` });
      res.end();
      return;
    }
    status = 206;
    headers["Content-Range"] = `bytes ${from}-${to}/${info.size}`;
  }
  headers["Content-Length"] = info.size === 0 ? 0 : to - from + 1;
  res.writeHead(status, headers);
  if (req.method === "HEAD" || info.size === 0) res.end();
  else createReadStream(path, { start: from, end: to }).pipe(res);
});

server.listen(Number(values.port), "127.0.0.1", () => {
  console.log(`http://127.0.0.1:${server.address().port}/`);
  for (const name of [...archives.keys()].sort()) console.log(`  /data/${name}`);
  if (archives.size === 0) console.log("  no archives: pass a .sqlite3 file or a directory of them");
});
