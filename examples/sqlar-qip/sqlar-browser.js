// <sqlar-browser src="bucket.sqlite3"> browses a SQLite Archive, such as a
// featherd bucket, from a static file. It never downloads the whole file:
// build/browse.wasm reads the SQLite format and says which 4 KiB blocks it
// needs, and this fetches them with HTTP range requests.
//
//   <script type="module" src="sqlar-browser.js"></script>
//   <sqlar-browser src="cve.sqlite3"></sqlar-browser>
//
// Attributes:
//   src       the archive's URL. Its server must answer range requests.
//   wasm      browse.wasm's URL [browse.wasm, beside this file]
//   prefetch  bytes to fetch first [262144]
//   key       the object to show. Set it to open one; it follows the
//             selection, which also fires a "sqlar-select" event.
//
// SqlarArchive is the part without a UI, and runs in Node too.

const INCOMPLETE = 0;
const STATUS = ["Incomplete", "Not_SQLite", "Unsupported", "Corrupt", "No_Archive", "Too_Large", "No_Such_Key", "Bad_Zlib", "Not_Open"];
const MESSAGE = {
  Not_SQLite: "This isn't a SQLite database.",
  Unsupported: "This database's sqlar table isn't one this can read.",
  Corrupt: "The database is damaged, or it changed while it was being read.",
  No_Archive: "This database has no sqlar table, so it isn't a SQLite Archive.",
  Too_Large: "That's too large to read here.",
  No_Such_Key: "There's no object with that key.",
  Bad_Zlib: "The object's compressed data is damaged.",
};

export class SqlarError extends Error {
  constructor(status, message = MESSAGE[status] ?? status) {
    super(message);
    this.name = "SqlarError";
    this.status = status;
  }
}

const encoder = new TextEncoder();
const lossy = new TextDecoder();

// SqlarArchive reads one archive over HTTP. The wasm instance's memory is
// the cache: fetched bytes are copied to their own offsets in it, and a
// bitmap marks the blocks that have arrived.
export class SqlarArchive {
  // What it has cost so far.
  requests = 0;
  bytes = 0;
  size = 0;

  #url;
  #fetch;
  #x;
  #block;
  #validator = null;
  #queue = Promise.resolve();
  #onprogress;
  // Blocks apart or closer are fetched as one range: a request costs more
  // than 16 KiB of bytes nobody asked for.
  #gap = 4;

  // open fetches the start of the archive and learns its size. wasm is
  // browse.wasm as a URL, bytes or a WebAssembly.Module.
  static async open(url, { wasm, fetch = globalThis.fetch, prefetch = 256 << 10, onprogress } = {}) {
    const a = new SqlarArchive();
    a.#url = url;
    a.#fetch = fetch;
    a.#onprogress = onprogress;
    let module = wasm;
    if (!(wasm instanceof WebAssembly.Module)) {
      const bytes = ArrayBuffer.isView(wasm) || wasm instanceof ArrayBuffer ? wasm : await (await fetch(wasm)).arrayBuffer();
      module = await WebAssembly.compile(bytes);
    }
    a.#x = new WebAssembly.Instance(module, {}).exports;
    a.#block = a.#x.block_size();

    const first = Math.max(a.#block, Math.ceil(prefetch / a.#block) * a.#block);
    const got = await a.#request(0, first - 1);
    a.size = got.total;
    if (!a.#x.open(a.size)) throw new SqlarError("Too_Large", "The archive is too large to open here.");
    a.#store(got);
    return a;
  }

  // Whether the whole file has been fetched.
  get complete() {
    const have = this.#bitmap(this.#x.have_ptr());
    const blocks = Math.ceil(this.size / this.#block);
    for (let i = 0; i < blocks; i++) {
      if (!(have[i >> 3] & (1 << (i & 7)))) return false;
    }
    return true;
  }

  // names lists every entry from the PRIMARY KEY index alone, a small part
  // of the file. Each is { key, name, size: -1, mtime: 0 }, where key is the
  // name's bytes and name is them as text. It includes any directory and
  // symlink entries, which aren't objects.
  names(options) {
    return this.#call(options, () => this.#x.list(0), parseList);
  }

  // list is names with each object's size and mtime, and without the
  // entries that aren't objects. It reads a page for every few rows, from
  // all over the file, so it suits a small archive, or one that's complete.
  list(options) {
    return this.#call(options, () => this.#x.list(1), parseList);
  }

  // stat is { size, mtime, stored }, where stored is about how many bytes
  // of the file get would need.
  stat(key, options) {
    return this.#call(options, () => this.#x.stat(this.#key(key)), (b) => {
      const v = new DataView(b.buffer);
      return { size: Number(v.getBigInt64(0, true)), mtime: Number(v.getBigInt64(8, true)), stored: Number(v.getBigInt64(16, true)) };
    });
  }

  // get is the object's bytes.
  get(key, options) {
    return this.#call(options, () => this.#x.get(this.#key(key)), (b) => b);
  }

  #key(key) {
    const bytes = typeof key === "string" ? encoder.encode(key) : key;
    if (bytes.length > this.#x.key_cap()) throw new SqlarError("No_Such_Key");
    new Uint8Array(this.#x.memory.buffer, this.#x.key_ptr(), bytes.length).set(bytes);
    return bytes.length;
  }

  #bitmap(ptr) {
    return new Uint8Array(this.#x.memory.buffer, ptr, this.#x.bitmap_size());
  }

  // #call runs one of the component's functions until it has the blocks
  // it needs. Calls take turns, since they share the bitmap of blocks
  // wanted. A signal stops it between passes.
  #call({ signal } = {}, run, parse) {
    const turn = this.#queue.then(async () => {
      for (;;) {
        signal?.throwIfAborted();
        // run writes the key, so it goes again on every pass.
        const r = BigInt.asUintN(64, run());
        if (!(r >> 63n)) {
          const ptr = Number(r >> 32n);
          const size = Number(r & 0xffffffffn);
          return parse(new Uint8Array(this.#x.memory.buffer.slice(ptr, ptr + size)));
        }
        const code = Number(r & 0xffffffffn);
        if (code !== INCOMPLETE) throw new SqlarError(STATUS[code] ?? `status ${code}`);
        const ranges = this.#wanted();
        if (ranges.length === 0) throw new Error("browse.wasm wants more of the file but didn't say which part");
        await this.#load(ranges, signal);
      }
    });
    this.#queue = turn.catch(() => {});
    return turn;
  }

  // #wanted turns the bitmap of blocks wanted into byte ranges.
  #wanted() {
    const want = this.#bitmap(this.#x.want_ptr());
    const ranges = [];
    let last = -Infinity;
    for (let i = 0; i < want.length * 8; i++) {
      if (!(want[i >> 3] & (1 << (i & 7)))) continue;
      if (i - last - 1 <= this.#gap) ranges.at(-1)[1] = i;
      else ranges.push([i, i]);
      last = i;
    }
    return ranges.map(([from, to]) => [from * this.#block, Math.min((to + 1) * this.#block, this.size) - 1]);
  }

  async #load(ranges, signal) {
    // Six at a time, as a browser allows a host over HTTP/1.1.
    const queue = ranges.slice();
    const worker = async () => {
      for (let r; (r = queue.shift()); ) this.#store(await this.#request(r[0], r[1], signal));
    };
    await Promise.all(Array.from({ length: Math.min(6, queue.length) }, worker));
  }

  async #request(from, to, signal) {
    const res = await this.#fetch(this.#url, { headers: { Range: `bytes=${from}-${to}` }, signal });
    this.requests++;
    let total;
    let start = from;
    if (res.status === 206) {
      const m = /^bytes (\d+)-(\d+)\/(\d+)$/.exec(res.headers.get("Content-Range") ?? "");
      if (!m) throw new Error("The server's range response has no usable Content-Range header.");
      start = Number(m[1]);
      total = Number(m[3]);
    } else if (res.status === 416 && from === 0) {
      return { start: 0, total: 0, body: new Uint8Array(0) }; // an empty file
    } else if (!res.ok) {
      throw new Error(`Fetching the archive failed: HTTP ${res.status}.`);
    }
    const body = new Uint8Array(await res.arrayBuffer());
    if (res.status === 200) {
      // The server ignored Range and sent the whole file.
      start = 0;
      total = body.length;
    } else if (start !== from || body.length !== Math.min(to, total - 1) - from + 1) {
      // Asking again would get the same answer, so don't.
      throw new Error("The server didn't send the range it was asked for.");
    }
    // Blocks fetched at different times must be from the same file.
    const validator = `${res.headers.get("ETag") ?? res.headers.get("Last-Modified") ?? ""} ${total}`;
    this.#validator ??= validator;
    if (validator !== this.#validator) {
      throw new SqlarError("Changed", "The archive changed while it was being read.");
    }
    this.bytes += body.length;
    return { start, total, body };
  }

  // #store copies fetched bytes into the file's place in memory and marks
  // the blocks they cover completely.
  #store({ start, body }) {
    if (body.length === 0) return;
    const end = start + body.length;
    if (end > this.size) throw new Error("The server sent bytes past the end of the archive.");
    new Uint8Array(this.#x.memory.buffer, this.#x.file_ptr() + start, body.length).set(body);
    const have = this.#bitmap(this.#x.have_ptr());
    const first = Math.ceil(start / this.#block);
    const last = end === this.size ? Math.ceil(end / this.#block) : Math.floor(end / this.#block);
    for (let i = first; i < last; i++) have[i >> 3] |= 1 << (i & 7);
    this.#onprogress?.(this);
  }
}

function parseList(b) {
  const v = new DataView(b.buffer);
  const out = [];
  for (let p = 0; p < b.length; ) {
    const n = v.getUint32(p, true);
    const key = b.subarray(p + 20, p + 20 + n);
    out.push({ key, name: lossy.decode(key), size: Number(v.getBigInt64(p + 4, true)), mtime: Number(v.getBigInt64(p + 12, true)) });
    p += 20 + n;
  }
  return out;
}

// ---- The element ----

// Rows drawn at once. A filter narrows a longer list.
const ROWS = 2000;
// Objects up to this size open as soon as they're selected.
const AUTOLOAD = 1 << 20;
// How much of a text object is shown.
const TEXT = 512 << 10;

const IMAGES = { png: "image/png", jpg: "image/jpeg", jpeg: "image/jpeg", gif: "image/gif", webp: "image/webp", avif: "image/avif", svg: "image/svg+xml", ico: "image/x-icon" };

const CSS = `
:host { display: block; color-scheme: light dark; font: 0.9rem/1.4 system-ui, sans-serif; border: 1px solid color-mix(in srgb, currentColor 25%, transparent); border-radius: 6px; overflow: hidden; height: 32rem; }
.frame { display: grid; grid-template: auto 1fr auto / minmax(12rem, 22rem) 1fr; height: 100%; }
header, footer { grid-column: 1 / -1; padding: 0.4rem 0.6rem; background: color-mix(in srgb, currentColor 6%, transparent); }
header { display: flex; gap: 0.6rem; align-items: center; }
header input { flex: 1; min-width: 0; font: inherit; padding: 0.2rem 0.4rem; }
footer { font-size: 0.8rem; opacity: 0.8; font-variant-numeric: tabular-nums; }
nav { overflow: auto; border-right: 1px solid color-mix(in srgb, currentColor 15%, transparent); }
ul { list-style: none; margin: 0; padding: 0; }
li button { display: flex; gap: 0.5rem; width: 100%; padding: 0.15rem 0.6rem; border: 0; background: none; color: inherit; font: 0.8rem/1.5 ui-monospace, monospace; text-align: left; cursor: pointer; }
li button:hover { background: color-mix(in srgb, currentColor 8%, transparent); }
li button[aria-current] { background: color-mix(in srgb, Highlight 35%, transparent); }
li .name { flex: 1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
li .size { opacity: 0.6; white-space: nowrap; }
.note { padding: 0.4rem 0.6rem; opacity: 0.7; font-size: 0.8rem; margin: 0; }
article { overflow: auto; padding: 0.6rem 0.8rem; min-width: 0; }
h2 { font: 600 0.95rem/1.3 ui-monospace, monospace; margin: 0 0 0.2rem; overflow-wrap: anywhere; }
.meta { margin: 0 0 0.6rem; opacity: 0.75; }
.meta a, .meta button { margin-left: 0.5rem; font: inherit; }
pre { margin: 0; font: 0.8rem/1.45 ui-monospace, monospace; white-space: pre-wrap; overflow-wrap: anywhere; }
img { max-width: 100%; height: auto; }
.error { color: light-dark(#a40000, #ff8a80); }
@media (max-width: 40rem) {
  .frame { grid-template: auto minmax(8rem, 35%) 1fr auto / 1fr; }
  nav { border-right: 0; border-bottom: 1px solid color-mix(in srgb, currentColor 15%, transparent); }
}
`;

function el(tag, props = {}, ...children) {
  const node = Object.assign(document.createElement(tag), props);
  node.append(...children);
  return node;
}

function formatBytes(n) {
  if (n < 1024) return `${n} B`;
  const units = ["KiB", "MiB", "GiB"];
  let u = -1;
  do {
    n /= 1024;
    u++;
  } while (n >= 1024 && u < units.length - 1);
  return `${n < 10 ? n.toFixed(1) : Math.round(n)} ${units[u]}`;
}

function hexDump(b) {
  const lines = [];
  for (let i = 0; i < b.length; i += 16) {
    const row = Array.from(b.subarray(i, i + 16));
    const hex = row.map((c) => c.toString(16).padStart(2, "0")).join(" ");
    const text = row.map((c) => (c >= 0x20 && c < 0x7f ? String.fromCharCode(c) : ".")).join("");
    lines.push(`${i.toString(16).padStart(8, "0")}  ${hex.padEnd(47)}  ${text}`);
  }
  return lines.join("\n");
}

// asText decodes the start of b, or returns null if it isn't UTF-8 text.
function asText(b) {
  const head = b.subarray(0, TEXT);
  if (head.includes(0)) return null;
  try {
    // stream: a character cut in two at the end isn't an error.
    return new TextDecoder("utf-8", { fatal: true }).decode(head, { stream: head.length < b.length });
  } catch {
    return null;
  }
}

class SqlarBrowser extends (globalThis.HTMLElement ?? Object) {
  static observedAttributes = ["src", "wasm", "prefetch", "key"];

  #archive = null;
  #entries = [];
  #selected = null; // the selected entry
  #load = null; // AbortController for the archive being opened
  #show = null; // AbortController for the object being shown
  #urls = [];
  #retried = false;
  #filter;
  #list;
  #detail;
  #status;

  constructor() {
    super();
    const root = this.attachShadow({ mode: "open" });
    this.#filter = el("input", { type: "search", placeholder: "Filter keys", ariaLabel: "Filter keys" });
    this.#list = el("nav", { ariaLabel: "Objects" });
    this.#detail = el("article");
    this.#status = el("footer", { role: "status" });
    root.append(el("style", {}, CSS), el("div", { className: "frame" }, el("header", {}, this.#filter), this.#list, this.#detail, this.#status));
    this.#filter.addEventListener("input", () => this.#renderList());
    this.#list.addEventListener("click", (e) => {
      const button = e.target.closest("button[data-i]");
      if (button) this.#select(this.#entries[button.dataset.i]);
    });
    this.#list.addEventListener("keydown", (e) => {
      if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
      const li = e.target.closest("li");
      const next = e.key === "ArrowDown" ? li?.nextElementSibling : li?.previousElementSibling;
      next?.querySelector("button")?.focus();
      e.preventDefault();
    });
  }

  connectedCallback() {
    this.#open();
  }

  disconnectedCallback() {
    this.#load?.abort();
    this.#show?.abort();
    this.#revoke();
  }

  attributeChangedCallback(name, old, value) {
    if (old === value || !this.isConnected) return;
    if (name === "key") {
      if (value !== (this.#selected?.name ?? null)) this.#selectKey(value);
    } else {
      this.#open();
    }
  }

  async #open() {
    this.#load?.abort();
    this.#show?.abort();
    const load = (this.#load = new AbortController());
    this.#archive = null;
    this.#entries = [];
    this.#selected = null;
    this.#list.replaceChildren();
    this.#detail.replaceChildren();
    const src = this.getAttribute("src");
    if (!src) {
      this.#status.textContent = "No archive: set the src attribute.";
      return;
    }
    this.#status.textContent = "Opening…";
    try {
      const archive = await SqlarArchive.open(new URL(src, document.baseURI), {
        wasm: new URL(this.getAttribute("wasm") ?? "browse.wasm", this.hasAttribute("wasm") ? document.baseURI : import.meta.url),
        prefetch: Number(this.getAttribute("prefetch")) || undefined,
        // A fetch that fails with the page's signal stops every pass.
        fetch: (url, init) => fetch(url, { ...init, signal: init?.signal ?? load.signal }),
        onprogress: () => this.#renderStatus(),
      });
      if (load.signal.aborted) return;
      this.#archive = archive;
      // Names first. Sizes come free when the first fetch got the whole
      // file, and otherwise as each object is opened.
      let entries = await archive.names({ signal: load.signal });
      if (archive.complete) entries = await archive.list({ signal: load.signal });
      this.#entries = entries;
      this.#retried = false;
      this.#renderList();
      this.#renderStatus();
      if (this.hasAttribute("key")) this.#selectKey(this.getAttribute("key"));
    } catch (err) {
      this.#failed(err, load.signal, this.#list);
    }
  }

  // #failed shows err in place, or reopens the archive once if it changed
  // under us.
  #failed(err, signal, place) {
    if (signal.aborted) return;
    if (err.status === "Changed" && !this.#retried) {
      this.#retried = true;
      this.#open();
      return;
    }
    place.replaceChildren(el("p", { className: "note error" }, err.message));
    this.#renderStatus();
  }

  #renderStatus() {
    const a = this.#archive;
    if (!a) return;
    const count = this.#entries.length ? `${this.#entries.length.toLocaleString()} keys · ` : "";
    this.#status.textContent = `${count}${formatBytes(a.bytes)} of ${formatBytes(a.size)} fetched in ${a.requests} ${a.requests === 1 ? "request" : "requests"}`;
  }

  #renderList() {
    const q = this.#filter.value.toLowerCase();
    const ul = el("ul");
    let matches = 0;
    this.#entries.forEach((e, i) => {
      if (q && !e.name.toLowerCase().includes(q)) return;
      if (++matches > ROWS) return;
      const button = el("button", { type: "button", title: e.name }, el("span", { className: "name" }, e.name));
      button.dataset.i = i;
      if (e.size >= 0) button.append(el("span", { className: "size" }, formatBytes(e.size)));
      if (e === this.#selected) button.setAttribute("aria-current", "true");
      ul.append(el("li", {}, button));
    });
    this.#list.replaceChildren(ul);
    if (matches > ROWS) {
      this.#list.append(el("p", { className: "note" }, `Showing ${ROWS.toLocaleString()} of ${matches.toLocaleString()}. Filter to narrow.`));
    } else if (matches === 0) {
      this.#list.append(el("p", { className: "note" }, this.#entries.length ? "No keys match." : "The archive is empty."));
    }
  }

  #selectKey(name) {
    if (name === null || !this.#archive) return;
    const entry = this.#entries.find((e) => e.name === name);
    if (entry) this.#select(entry);
    else this.#detail.replaceChildren(el("h2", {}, name), el("p", { className: "error" }, MESSAGE.No_Such_Key));
  }

  #revoke() {
    for (const url of this.#urls.splice(0)) URL.revokeObjectURL(url);
  }

  async #select(entry) {
    this.#show?.abort();
    const show = (this.#show = new AbortController());
    this.#list.querySelector("[aria-current]")?.removeAttribute("aria-current");
    this.#selected = entry;
    const i = this.#entries.indexOf(entry);
    const button = this.#list.querySelector(`button[data-i="${i}"]`);
    button?.setAttribute("aria-current", "true");
    button?.scrollIntoView({ block: "nearest" });
    if (this.getAttribute("key") !== entry.name) this.setAttribute("key", entry.name);
    this.dispatchEvent(new CustomEvent("sqlar-select", { detail: { key: entry.name }, bubbles: true }));

    const meta = el("p", { className: "meta" }, "Loading…");
    const body = el("div");
    this.#detail.replaceChildren(el("h2", {}, entry.name), meta, body);
    this.#revoke();
    try {
      const stat = await this.#archive.stat(entry.key, { signal: show.signal });
      if (show.signal.aborted) return;
      // Fill in the size the names-only list didn't have.
      if (entry.size < 0 && button) button.append(el("span", { className: "size" }, formatBytes(stat.size)));
      entry.size = stat.size;
      entry.mtime = stat.mtime;
      const when = new Date(stat.mtime * 1000);
      meta.replaceChildren(`${formatBytes(stat.size)} · `, el("time", { dateTime: when.toISOString() }, when.toLocaleString()));
      const read = async () => {
        body.replaceChildren(el("p", { className: "note" }, "Loading…"));
        const bytes = await this.#archive.get(entry.key, { signal: show.signal });
        if (show.signal.aborted) return;
        this.#preview(entry, bytes, meta, body);
      };
      if (stat.stored <= AUTOLOAD) {
        await read();
      } else {
        const button = el("button", { type: "button" }, `Load ${formatBytes(stat.stored)}`);
        button.addEventListener("click", () => read().catch((err) => this.#failed(err, show.signal, body)));
        body.replaceChildren(button);
      }
    } catch (err) {
      if (err.status === "No_Such_Key") err.message = "This entry is a directory or a symlink, not an object.";
      this.#failed(err, show.signal, body);
    }
  }

  #preview(entry, bytes, meta, body) {
    const base = entry.name.split("/").pop() || "object";
    const ext = base.includes(".") ? base.split(".").pop().toLowerCase() : "";
    const blob = (type) => {
      const url = URL.createObjectURL(new Blob([bytes], { type }));
      this.#urls.push(url);
      return url;
    };
    meta.append(el("a", { href: blob("application/octet-stream"), download: base }, "Download"));
    if (IMAGES[ext]) {
      // An <img> doesn't run an SVG's scripts.
      body.replaceChildren(el("img", { src: blob(IMAGES[ext]), alt: entry.name }));
      return;
    }
    let text = asText(bytes);
    if (text === null) {
      const head = bytes.subarray(0, 4096);
      body.replaceChildren(el("pre", {}, hexDump(head)));
      if (head.length < bytes.length) body.append(el("p", { className: "note" }, `The first ${formatBytes(head.length)} of ${formatBytes(bytes.length)}.`));
      return;
    }
    if (ext === "json" && bytes.length <= TEXT) {
      try {
        text = JSON.stringify(JSON.parse(text), null, 2);
      } catch {
        // Shown as it is.
      }
    }
    // Text only, never markup: an object's HTML isn't trusted.
    body.replaceChildren(el("pre", {}, text));
    if (bytes.length > TEXT) body.append(el("p", { className: "note" }, `The first ${formatBytes(TEXT)} of ${formatBytes(bytes.length)}.`));
  }
}

globalThis.customElements?.define("sqlar-browser", SqlarBrowser);
