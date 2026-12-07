// Package sqlite reads SQLite Archives (https://sqlite.org/sqlar.html)
// straight from the bytes of a database file, following
// https://sqlite.org/fileformat2.html. It only reads: it walks the schema
// on page 1, the sqlar table's b-tree and the b-tree of its PRIMARY KEY
// index, and follows overflow chains.
//
// Nothing allocates and nothing recurses. Every page number, offset and
// length read from the file is checked before it's used, so a corrupt or
// hostile file is an error, not a trap, and every loop is bounded by the
// file's page count.
//
// A DB can also be sparse: only some of the file has been loaded, and a
// bitmap says which blocks. Reading a block that isn't there is Missing,
// and marks it in a second bitmap of the blocks to load before trying again.
package sqlite

// Deeper than any real b-tree: a file this size has at most a few levels.
MAX_DEPTH :: 32

Error :: enum u32 {
	None,
	Not_SQLite,  // no SQLite header
	Unsupported, // UTF-16 text, or a sqlar table without a rowid or its PRIMARY KEY index
	Corrupt,
	No_Archive,  // no sqlar table
	Too_Large,   // a value didn't fit its buffer
	Missing,     // a sparse DB: the blocks marked in want aren't loaded yet
}

// The unit of a sparse DB's bitmaps, whatever the file's page size.
BLOCK :: 4096

DB :: struct {
	data:       []u8,
	page_size:  int,
	usable:     int, // page_size less the reserved bytes at the end of each page
	page_count: int,
	err_at:     int, // the file offset the last error applies to
	// A sparse DB: bit i is byte i/8's bit i%8, for file block i. have is
	// the blocks that are loaded, and nil means all of them. A read sets
	// the bits of want for the blocks it found missing.
	have, want: []u8,
}

// present reports whether data[from:to] is loaded, marking in want the
// blocks that aren't.
present :: proc "contextless" (db: ^DB, from, to: int) -> bool {
	if db.have == nil {
		return true
	}
	ok := true
	for blk in from / BLOCK ..= (to - 1) / BLOCK {
		if db.have[blk / 8] & (1 << uint(blk % 8)) == 0 {
			db.want[blk / 8] |= 1 << uint(blk % 8)
			ok = false
		}
	}
	return ok
}

fail :: proc "contextless" (db: ^DB, at: int, e: Error) -> Error {
	db.err_at = at
	return e
}

be16 :: proc "contextless" (b: []u8, at: int) -> int {
	return int(b[at]) << 8 | int(b[at + 1])
}

be32 :: proc "contextless" (b: []u8, at: int) -> u32 {
	return u32(b[at]) << 24 | u32(b[at + 1]) << 16 | u32(b[at + 2]) << 8 | u32(b[at + 3])
}

// varint reads a SQLite varint from b[pos:end]: big-endian, 7 bits a byte,
// and all 8 bits of a ninth.
varint :: proc "contextless" (b: []u8, pos, end: int) -> (v: u64, next: int, ok: bool) {
	for i in 0 ..< 8 {
		if pos + i >= end {
			return
		}
		c := b[pos + i]
		v = v << 7 | u64(c & 0x7f)
		if c < 0x80 {
			return v, pos + i + 1, true
		}
	}
	if pos + 8 >= end {
		return
	}
	return v << 8 | u64(b[pos + 8]), pos + 9, true
}

open :: proc "contextless" (data: []u8) -> (db: DB, err: Error) {
	return open_sparse(data, nil, nil)
}

// open_sparse opens a file of len(data) bytes of which only the blocks in
// have are loaded. have and want each hold a bit for every block.
open_sparse :: proc "contextless" (data, have, want: []u8) -> (db: DB, err: Error) {
	db.data = data
	db.have, db.want = have, want
	if len(data) == 0 {
		return db, fail(&db, 0, .No_Archive) // a new, empty database
	}
	if len(data) < 100 {
		return db, fail(&db, 0, .Not_SQLite)
	}
	if !present(&db, 0, 100) {
		return db, fail(&db, 0, .Missing)
	}
	if string(data[:16]) != "SQLite format 3\x00" {
		return db, fail(&db, 0, .Not_SQLite)
	}
	ps := be16(data, 16)
	if ps == 1 {
		ps = 65536
	}
	if ps < 512 || ps & (ps - 1) != 0 {
		return db, fail(&db, 16, .Corrupt)
	}
	db.page_size = ps
	db.usable = ps - int(data[20])
	if db.usable < 480 {
		return db, fail(&db, 20, .Corrupt)
	}
	if enc := be32(data, 56); enc != 0 && enc != 1 {
		return db, fail(&db, 56, .Unsupported) // UTF-16
	}
	db.page_count = len(data) / ps
	// The header's page count is valid when its version matches the change
	// counter. A file shorter than that was cut off.
	if n := be32(data, 28); n != 0 && be32(data, 24) == be32(data, 92) {
		if u64(n) > u64(db.page_count) {
			return db, fail(&db, 28, .Corrupt)
		}
		db.page_count = int(n)
	}
	if db.page_count == 0 {
		return db, fail(&db, 0, .Corrupt)
	}
	return db, .None
}

LEAF_TABLE :: 13
INTERIOR_TABLE :: 5
LEAF_INDEX :: 10
INTERIOR_INDEX :: 2

Page :: struct {
	b:      []u8,
	base:   int, // its offset in the file
	hdr:    int, // its b-tree header's offset in b: 100 on page 1, else 0
	kind:   u8,
	ncells: int,
	cells:  int, // the cell pointer array's offset in b
	right:  u32, // interior pages: the right-most child
}

is_leaf :: proc "contextless" (kind: u8) -> bool {
	return kind == LEAF_TABLE || kind == LEAF_INDEX
}

is_index :: proc "contextless" (kind: u8) -> bool {
	return kind == LEAF_INDEX || kind == INTERIOR_INDEX
}

// load reads b-tree page no. at is the file offset of the pointer to it,
// for errors.
load :: proc "contextless" (db: ^DB, no: u32, at: int) -> (p: Page, err: Error) {
	if no < 1 || u64(no) > u64(db.page_count) {
		return p, fail(db, at, .Corrupt)
	}
	p.base = int(no - 1) * db.page_size
	if !present(db, p.base, p.base + db.page_size) {
		return p, fail(db, at, .Missing)
	}
	p.b = db.data[p.base:p.base + db.page_size]
	p.hdr = 100 if no == 1 else 0
	p.kind = p.b[p.hdr]
	switch p.kind {
	case LEAF_TABLE, LEAF_INDEX:
		p.cells = p.hdr + 8
	case INTERIOR_TABLE, INTERIOR_INDEX:
		p.cells = p.hdr + 12
		p.right = be32(p.b, p.hdr + 8)
	case:
		return p, fail(db, p.base + p.hdr, .Corrupt)
	}
	p.ncells = be16(p.b, p.hdr + 3)
	if p.cells + 2 * p.ncells > db.usable {
		return p, fail(db, p.base + p.hdr + 3, .Corrupt)
	}
	return p, .None
}

Cell :: struct {
	left:     u32, // interior cells: the child page to its left
	rowid:    i64, // table cells
	size:     int, // the payload's size; none for interior table cells
	local:    []u8, // the part of the payload on the page
	overflow: u32, // the first overflow page, when local is shorter than size
	at:       int, // the cell's offset in the file
}

// cell reads cell i of page p.
cell :: proc "contextless" (db: ^DB, p: ^Page, i: int) -> (c: Cell, err: Error) {
	ptr := p.cells + 2 * i
	off := be16(p.b, ptr)
	c.at = p.base + off
	end := db.usable
	if off < p.cells + 2 * p.ncells || off >= end {
		return c, fail(db, p.base + ptr, .Corrupt)
	}
	pos := off
	if !is_leaf(p.kind) {
		if pos + 4 > end {
			return c, fail(db, c.at, .Corrupt)
		}
		c.left = be32(p.b, pos)
		pos += 4
	}
	if p.kind == INTERIOR_TABLE {
		key, _, ok := varint(p.b, pos, end)
		if !ok {
			return c, fail(db, c.at, .Corrupt)
		}
		c.rowid = i64(key)
		return c, .None
	}
	size, next, ok := varint(p.b, pos, end)
	if !ok || size > u64(len(db.data)) {
		return c, fail(db, c.at, .Corrupt)
	}
	pos = next
	if p.kind == LEAF_TABLE {
		key: u64
		key, pos, ok = varint(p.b, pos, end)
		if !ok {
			return c, fail(db, c.at, .Corrupt)
		}
		c.rowid = i64(key)
	}
	// How much of the payload is on the page (fileformat2 §1.6).
	u := db.usable
	x := u - 35 if p.kind == LEAF_TABLE else (u - 12) * 64 / 255 - 23
	m := (u - 12) * 32 / 255 - 23
	c.size = int(size)
	local := c.size
	if c.size > x {
		k := m + (c.size - m) % (u - 4)
		local = k if k <= x else m
	}
	spill := 4 if local < c.size else 0
	if pos + local + spill > end {
		return c, fail(db, c.at, .Corrupt)
	}
	c.local = p.b[pos:pos + local]
	if spill > 0 {
		c.overflow = be32(p.b, pos + local)
	}
	return c, .None
}

// read copies the start of c's payload, as much as fits in dst, following
// its overflow chain.
//
// In a sparse DB the chain can only be followed as far as it's loaded. A
// chain is usually a run of consecutive pages, so where it stops, read
// asks for the pages after the missing one too: 16 of them, or 8 times as
// many as it has just seen in a row, and no more than the payload needs.
read :: proc "contextless" (db: ^DB, c: ^Cell, dst: []u8) -> (n: int, err: Error) {
	want := min(len(dst), c.size)
	n = copy(dst[:want], c.local)
	pg := c.overflow
	hops, run := 0, 0
	for n < want {
		hops += 1
		if pg < 1 || u64(pg) > u64(db.page_count) || hops > db.page_count {
			return n, fail(db, c.at, .Corrupt)
		}
		start := int(pg - 1) * db.page_size
		if !present(db, start, start + db.page_size) {
			pages := (want - n + db.usable - 5) / (db.usable - 4)
			pages = min(pages, max(16, 8 * run), db.page_count - int(pg) + 1)
			present(db, start, start + pages * db.page_size)
			return n, fail(db, c.at, .Missing)
		}
		run = run + 1 if be32(db.data, start) == pg + 1 else 0
		pg = be32(db.data, start)
		n += copy(dst[n:want], db.data[start + 4:start + db.usable])
	}
	return n, .None
}

Kind :: enum u8 {
	Null,
	Int,
	Float,
	Text,
	Blob,
}

Value :: struct {
	kind: Kind,
	i:    i64,
	f:    f64,
	b:    []u8, // text and blobs
}

// serial_size is the size of a value of serial type t, or -1 for the
// reserved types.
serial_size :: proc "contextless" (t: u64) -> i64 {
	switch t {
	case 0, 8, 9: return 0
	case 1, 2, 3, 4: return i64(t)
	case 5: return 6
	case 6, 7: return 8
	case 10, 11: return -1
	}
	return i64((t - 12) / 2)
}

// column decodes column col of a record, given the first len(buf) bytes
// of its size bytes. It's Too_Large when the column is past buf but within
// the record. A column past the record's end is NULL, as SQLite reads a
// row written before ALTER TABLE ADD COLUMN.
column :: proc "contextless" (buf: []u8, size: int, col: int) -> (v: Value, err: Error) {
	hsize, p, ok := varint(buf, 0, len(buf))
	if !ok {
		return v, .Too_Large if len(buf) < size else .Corrupt
	}
	if hsize > u64(size) {
		return v, .Corrupt
	}
	if hsize > u64(len(buf)) {
		return v, .Too_Large
	}
	hend := int(hsize)
	body := i64(hend)
	for i := 0; p < hend; i += 1 {
		t: u64
		t, p, ok = varint(buf, p, hend)
		if !ok {
			return v, .Corrupt
		}
		n := serial_size(t)
		if n < 0 || body + n > i64(size) {
			return v, .Corrupt
		}
		if i < col {
			body += n
			continue
		}
		if body + n > i64(len(buf)) {
			return v, .Too_Large
		}
		at := int(body)
		b := buf[at:at + int(n)]
		switch t {
		case 0:
			v.kind = .Null
		case 1, 2, 3, 4, 5, 6:
			v.kind = .Int
			v.i = i64(i8(b[0])) // sign-extend the first byte
			for c in b[1:] {
				v.i = v.i << 8 | i64(c)
			}
		case 7:
			v.kind = .Float
			bits: u64
			for c in b {
				bits = bits << 8 | u64(c)
			}
			v.f = transmute(f64)bits
		case 8, 9:
			v.kind = .Int
			v.i = i64(t - 8)
		case:
			v.kind = .Blob if t % 2 == 0 else .Text
			v.b = b
		}
		return v, .None
	}
	return v, .None
}

// as_int reads an INT column, which SQLite may have stored as a REAL.
as_int :: proc "contextless" (v: Value) -> (i: i64, ok: bool) {
	#partial switch v.kind {
	case .Int:
		return v.i, true
	case .Float:
		if v.f > -9.2e18 && v.f < 9.2e18 {
			return i64(v.f), true
		}
	}
	return 0, false
}

// S_IFREG within S_IFMT: the regular files, which are the archive's
// objects. Directory and symlink entries aren't.
is_file :: proc "contextless" (mode: Value) -> bool {
	m, ok := as_int(mode)
	return ok && m & 0o170000 == 0o100000
}

// Iter walks a b-tree in order: every leaf cell, and for an index the
// entries held in its interior cells too, between their children.
Iter :: struct {
	db:     ^DB,
	index:  bool,
	stack:  [MAX_DEPTH]Frame,
	sp:     int,
	visits: int,
	// In a sparse DB, how many child pages weren't loaded. next skips
	// them, so one walk asks for every missing page of a level at once,
	// and the walk is complete only if this is 0 at its end.
	missing: int,
}

// On an interior page with n cells, step 2k visits child k (the right-most
// child when k = n), and step 2k+1 yields index cell k.
Frame :: struct {
	page: Page,
	step: int,
}

iter :: proc "contextless" (it: ^Iter, db: ^DB, root: u32, at: int) -> Error {
	it^ = {db = db}
	p, err := load(db, root, at)
	if err != .None {
		return err
	}
	it.index = is_index(p.kind)
	it.stack[0] = {page = p}
	it.sp = 1
	it.visits = 1
	return .None
}

next :: proc "contextless" (it: ^Iter) -> (c: Cell, ok: bool, err: Error) {
	db := it.db
	for it.sp > 0 {
		f := &it.stack[it.sp - 1]
		p := &f.page
		if is_leaf(p.kind) {
			if f.step < p.ncells {
				f.step += 1
				c, err = cell(db, p, f.step - 1)
				return c, err == .None, err
			}
			it.sp -= 1
			continue
		}
		if f.step > 2 * p.ncells {
			it.sp -= 1
			continue
		}
		k := f.step / 2
		f.step += 1
		if f.step % 2 == 0 { // the step taken was odd: cell k itself
			if it.index {
				c, err = cell(db, p, k)
				return c, err == .None, err
			}
			continue
		}
		child := p.right
		at := p.base + p.hdr + 8
		if k < p.ncells {
			left: Cell
			if left, err = cell(db, p, k); err != .None {
				return
			}
			child, at = left.left, left.at
		}
		// Every page is visited at most once, so a cycle can't loop.
		it.visits += 1
		if it.sp == MAX_DEPTH || it.visits > db.page_count {
			return c, false, fail(db, at, .Corrupt)
		}
		cp: Page
		if cp, err = load(db, child, at); err == .Missing {
			it.missing += 1
			err = .None
			continue
		} else if err != .None {
			return
		}
		if is_index(cp.kind) != it.index {
			return c, false, fail(db, cp.base + cp.hdr, .Corrupt)
		}
		it.stack[it.sp] = {page = cp}
		it.sp += 1
	}
	return c, false, .None
}

// find_row finds the row with rowid in the table b-tree at root.
find_row :: proc "contextless" (db: ^DB, root: u32, rowid: i64, at: int) -> (c: Cell, err: Error) {
	pg, from := root, at
	for _ in 0 ..< MAX_DEPTH {
		p: Page
		if p, err = load(db, pg, from); err != .None {
			return
		}
		switch p.kind {
		case LEAF_TABLE:
			for i in 0 ..< p.ncells {
				if c, err = cell(db, &p, i); err != .None || c.rowid == rowid {
					return
				}
			}
			return c, fail(db, at, .Corrupt) // the index has a row the table doesn't
		case INTERIOR_TABLE:
			pg, from = p.right, p.base + p.hdr + 8
			for i in 0 ..< p.ncells {
				if c, err = cell(db, &p, i); err != .None {
					return
				}
				if rowid <= c.rowid {
					pg, from = c.left, c.at
					break
				}
			}
		case:
			return c, fail(db, p.base + p.hdr, .Corrupt)
		}
	}
	return c, fail(db, at, .Corrupt)
}

// Entry is an index cell of the sqlar PRIMARY KEY: a name and its rowid.
Entry :: struct {
	name:  Value,
	rowid: i64,
}

// entry reads index cell c into scratch.
entry :: proc "contextless" (db: ^DB, c: ^Cell, scratch: []u8) -> (e: Entry, err: Error) {
	n: int
	if n, err = read(db, c, scratch); err != .None {
		return
	}
	buf := scratch[:n]
	if e.name, err = column(buf, c.size, 0); err != .None {
		return e, fail(db, c.at, err)
	}
	id: Value
	if id, err = column(buf, c.size, 1); err != .None {
		return e, fail(db, c.at, err)
	}
	if id.kind != .Int {
		return e, fail(db, c.at, .Corrupt)
	}
	e.rowid = id.i
	return e, .None
}

// compare orders an index value against a TEXT key the way SQLite's
// BINARY collation does: NULLs and numbers first, then text by its bytes,
// then blobs.
compare :: proc "contextless" (v: Value, key: []u8) -> int {
	#partial switch v.kind {
	case .Text:
		for i in 0 ..< min(len(v.b), len(key)) {
			if v.b[i] != key[i] {
				return -1 if v.b[i] < key[i] else 1
			}
		}
		return len(v.b) - len(key)
	case .Blob:
		return 1
	}
	return -1
}

// find_name searches the index b-tree at root for key, giving its rowid.
find_name :: proc "contextless" (db: ^DB, root: u32, key: []u8, scratch: []u8) -> (rowid: i64, found: bool, err: Error) {
	pg, from := root, 0
	for _ in 0 ..< MAX_DEPTH {
		p: Page
		if p, err = load(db, pg, from); err != .None {
			return
		}
		if !is_index(p.kind) {
			return 0, false, fail(db, p.base + p.hdr, .Corrupt)
		}
		next, next_at := p.right, p.base + p.hdr + 8
		for i in 0 ..< p.ncells {
			c: Cell
			if c, err = cell(db, &p, i); err != .None {
				return
			}
			e: Entry
			if e, err = entry(db, &c, scratch); err != .None {
				return
			}
			cmp := compare(e.name, key)
			if cmp == 0 {
				return e.rowid, true, .None
			}
			if cmp > 0 {
				next, next_at = c.left, c.at
				break
			}
		}
		if is_leaf(p.kind) {
			return 0, false, .None
		}
		pg, from = next, next_at
	}
	return 0, false, fail(db, from, .Corrupt)
}

Archive :: struct {
	table: u32, // the sqlar table's root page
	index: u32, // its PRIMARY KEY index's root page
}

// find_archive reads the schema on page 1 for the sqlar table and the
// index SQLite makes for its PRIMARY KEY (name).
find_archive :: proc "contextless" (db: ^DB, scratch: []u8) -> (a: Archive, err: Error) {
	it: Iter
	if err = iter(&it, db, 1, 0); err != .None {
		return
	}
	if it.index {
		return a, fail(db, 100, .Corrupt)
	}
	table_at := 0
	for {
		c: Cell
		ok: bool
		if c, ok, err = next(&it); !ok {
			break
		}
		n: int
		if n, err = read(db, &c, scratch); err != .None {
			return
		}
		buf := scratch[:n]
		// type, name, tbl_name and rootpage come before sql, which may not fit.
		cols: [4]Value
		for i in 0 ..< 4 {
			if cols[i], err = column(buf, c.size, i); err != .None {
				return a, fail(db, c.at, err)
			}
		}
		root, rok := as_int(cols[3])
		if !rok || root < 0 || root > i64(db.page_count) {
			continue // views and triggers have rootpage 0
		}
		if text_is(cols[0], "table") && text_fold(cols[1], "sqlar") {
			a.table, table_at = u32(root), c.at
		} else if text_is(cols[0], "index") && text_fold(cols[2], "sqlar") && text_prefix_fold(cols[1], "sqlite_autoindex_sqlar_") {
			a.index = u32(root)
		}
	}
	if err != .None {
		return
	}
	if it.missing > 0 {
		return a, fail(db, 0, .Missing)
	}
	if a.table == 0 {
		return a, fail(db, 0, .No_Archive)
	}
	// A WITHOUT ROWID table is stored as an index, and has no separate
	// PRIMARY KEY index.
	p: Page
	if p, err = load(db, a.table, table_at); err != .None {
		return
	}
	if is_index(p.kind) || a.index == 0 {
		return a, fail(db, table_at, .Unsupported)
	}
	return a, .None
}

text_is :: proc "contextless" (v: Value, s: string) -> bool {
	return v.kind == .Text && string(v.b) == s
}

lower :: proc "contextless" (c: u8) -> u8 {
	return c + 32 if c >= 'A' && c <= 'Z' else c
}

// text_fold compares as SQLite compares names: ASCII case-insensitively.
text_fold :: proc "contextless" (v: Value, s: string) -> bool {
	return v.kind == .Text && len(v.b) == len(s) && text_prefix_fold(v, s)
}

text_prefix_fold :: proc "contextless" (v: Value, s: string) -> bool {
	if v.kind != .Text || len(v.b) < len(s) {
		return false
	}
	for i in 0 ..< len(s) {
		if lower(v.b[i]) != lower(s[i]) {
			return false
		}
	}
	return true
}
