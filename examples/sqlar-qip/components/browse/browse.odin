// browse reads a SQLite Archive that is only partly loaded, for a browser
// that fetches the file a few HTTP range requests at a time. It lists and
// gets objects as list-objects and get-object do, but it isn't a QIP
// Content component: its memory grows to hold the file, and a call can
// answer Incomplete.
//
// The host calls open with the file's size, copies whatever bytes it has
// to their own offsets from file_ptr, and sets a bit at have_ptr for each
// whole 4 KiB block it copied. Then it calls list, stat or get. A call
// that reaches a block that isn't loaded answers Incomplete and leaves
// the blocks it needs marked at want_ptr. The host loads those and calls
// again. The file doesn't change, so each call gets at least one b-tree
// level further than the last, and a walk over a whole tree asks for
// every missing page of a level at once.
//
// Every call returns a u64. With the top bit clear it's an output range,
// pointer << 32 | length. With it set, the low 32 bits are a Status.
package browse

import "base:intrinsics"
import sq "../sqlite"
import "../zlib"

WASM_PAGE :: 65536
// A wasm32 int is 32 bits, so everything stays under 2 GiB.
FILE_CAP :: 1 << 30
OBJECT_CAP :: 256 << 20
// The longest name it reads. featherd's keys are at most 1,024 bytes.
NAME_CAP :: 64 << 10

Status :: enum u32 {
	Incomplete  = 0, // load the blocks marked at want_ptr and call again
	Not_SQLite  = 1,
	Unsupported = 2, // UTF-16, or a sqlar table SQLite's shell wouldn't make
	Corrupt     = 3,
	No_Archive  = 4, // the database has no sqlar table
	Too_Large   = 5, // a name over 64 KiB, an object over 256 MiB, or no memory
	No_Such_Key = 6,
	Bad_Zlib    = 7, // compressed data that doesn't inflate to its size
	Not_Open    = 8,
}

key_buf: [NAME_CAP]u8
entry_buf: [NAME_CAP + 64]u8

file: []u8
have: []u8
want: []u8
// Memory past the file, grown as outputs need it and reused by each call.
scratch_base: int
error_at: int

at :: proc "contextless" (ptr: int, size: int) -> []u8 {
	return ([^]u8)(uintptr(ptr))[:size]
}

// open makes room for a file of size bytes and its two bitmaps. It
// returns 0 if there isn't the memory, or if it has been called before.
@(export)
open :: proc "contextless" (size: u32) -> u32 {
	if scratch_base != 0 || size > FILE_CAP {
		return 0
	}
	bitmap := (int(size) + sq.BLOCK * 8 - 1) / (sq.BLOCK * 8)
	maps := (2 * bitmap + WASM_PAGE - 1) / WASM_PAGE
	pages := maps + (int(size) + WASM_PAGE - 1) / WASM_PAGE
	// At least one page, so scratch_base is set even for an empty file.
	pages = max(pages, 1)
	old := intrinsics.wasm_memory_grow(0, uintptr(pages))
	if old < 0 {
		return 0
	}
	base := old * WASM_PAGE
	have = at(base, bitmap)
	want = at(base + bitmap, bitmap)
	file = at(base + maps * WASM_PAGE, int(size))
	scratch_base = (old + pages) * WASM_PAGE
	return 1
}

@(export) block_size :: proc "contextless" () -> u32 { return sq.BLOCK }
@(export) file_ptr :: proc "contextless" () -> u32 { return u32(uintptr(raw_data(file))) }
@(export) have_ptr :: proc "contextless" () -> u32 { return u32(uintptr(raw_data(have))) }
@(export) want_ptr :: proc "contextless" () -> u32 { return u32(uintptr(raw_data(want))) }
@(export) bitmap_size :: proc "contextless" () -> u32 { return u32(len(have)) }
@(export) key_ptr :: proc "contextless" () -> u32 { return u32(uintptr(&key_buf[0])) }
@(export) key_cap :: proc "contextless" () -> u32 { return NAME_CAP }
// The file offset the last Corrupt or Unsupported status applies to.
@(export) error_offset :: proc "contextless" () -> u32 { return u32(error_at) }

// reserve returns the first n bytes of scratch memory, growing memory to
// fit, or nil if it can't. What an earlier reserve returned stays valid,
// and keeps its bytes.
reserve :: proc "contextless" (n: int) -> []u8 {
	if n < 0 || n > 2 * OBJECT_CAP {
		return nil
	}
	need := (scratch_base + n + WASM_PAGE - 1) / WASM_PAGE
	size := intrinsics.wasm_memory_size(0)
	if need > size && intrinsics.wasm_memory_grow(0, uintptr(need - size)) < 0 {
		return nil
	}
	return at(scratch_base, n)
}

status :: proc "contextless" (s: Status) -> u64 {
	return (u64(1) << 63) | u64(s)
}

failed :: proc "contextless" (db: ^sq.DB, e: sq.Error) -> u64 {
	error_at = db.err_at
	#partial switch e {
	case .Missing:     return status(.Incomplete)
	case .Not_SQLite:  return status(.Not_SQLite)
	case .Unsupported: return status(.Unsupported)
	case .No_Archive:  return status(.No_Archive)
	case .Too_Large:   return status(.Too_Large)
	}
	return status(.Corrupt)
}

result :: proc "contextless" (b: []u8) -> u64 {
	return (u64(uintptr(raw_data(b))) << 32) | u64(len(b))
}

// start opens the file for one call, with nothing wanted yet.
start :: proc "contextless" () -> (db: sq.DB, a: sq.Archive, err: sq.Error) {
	for &b in want {
		b = 0
	}
	if db, err = sq.open_sparse(file, have, want); err != .None {
		return
	}
	a, err = sq.find_archive(&db, entry_buf[:])
	return
}

Row :: struct {
	cell:  sq.Cell,
	mode:  sq.Value,
	mtime: i64,
	size:  i64,
}

// row finds a row by rowid and reads the columns before data. They're
// nearly always on the row's own page, so this doesn't ask for the
// overflow pages that hold the object.
row :: proc "contextless" (db: ^sq.DB, a: sq.Archive, rowid: i64, from: int) -> (r: Row, err: sq.Error) {
	if r.cell, err = sq.find_row(db, a.table, rowid, from); err != .None {
		return
	}
	buf := r.cell.local
	// Columns: name, mode, mtime, sz, data.
	cols: [4]sq.Value
	for i := 1; i < 4; i += 1 {
		cols[i], err = sq.column(buf, r.cell.size, i)
		if err == .Too_Large && raw_data(buf) == raw_data(r.cell.local) && len(buf) < r.cell.size {
			// A very long name pushed them off the page.
			n: int
			if n, err = sq.read(db, &r.cell, entry_buf[:]); err != .None {
				return
			}
			buf = entry_buf[:n]
			i = 0
			continue
		}
		if err != .None {
			return r, sq.fail(db, r.cell.at, err)
		}
	}
	r.mode = cols[1]
	r.mtime, _ = sq.as_int(cols[2])
	ok: bool
	if r.size, ok = sq.as_int(cols[3]); !ok || r.size < 0 {
		return r, sq.fail(db, r.cell.at, .Corrupt)
	}
	return r, .None
}

Writer :: struct {
	buf: []u8,
	n:   int,
}

// room makes sure k more bytes fit.
room :: proc "contextless" (w: ^Writer, k: int) -> bool {
	if w.n + k <= len(w.buf) {
		return true
	}
	w.buf = reserve(max(2 * len(w.buf), w.n + k, 1 << 20))
	return w.buf != nil
}

put :: proc "contextless" (w: ^Writer, v: u64, bytes: int) {
	for i in 0 ..< bytes {
		w.buf[w.n + i] = u8(v >> uint(8 * i))
	}
	w.n += bytes
}

// list writes a record for each entry, sorted by name in byte order:
//
//	u32 the name's length
//	i64 size in bytes, or -1 if it wasn't read
//	i64 mtime in Unix seconds
//	the name
//
// all little-endian and unaligned. With sizes = 0 it reads only the
// PRIMARY KEY index, a small part of the file, and lists every entry.
// Otherwise it also reads each row, which touches pages all over the
// file, and lists only the regular files, as list-objects does.
@(export)
list :: proc "contextless" (sizes: u32) -> u64 {
	if scratch_base == 0 {
		return status(.Not_Open)
	}
	db, a, err := start()
	if err != .None {
		return failed(&db, err)
	}
	it: sq.Iter
	if err = sq.iter(&it, &db, a.index, 0); err != .None {
		return failed(&db, err)
	}
	if !it.index {
		return status(.Corrupt)
	}
	w: Writer
	missing := 0
	for {
		c: sq.Cell
		ok: bool
		if c, ok, err = sq.next(&it); !ok {
			break
		}
		e: sq.Entry
		if e, err = sq.entry(&db, &c, entry_buf[:]); err == .Missing {
			missing += 1
			continue
		} else if err != .None {
			break
		}
		if e.name.kind != .Text && e.name.kind != .Blob {
			continue // featherd can't name it either
		}
		size, mtime: i64 = -1, 0
		if sizes != 0 {
			r: Row
			// row may reuse entry_buf, which holds the name.
			if r, err = row(&db, a, e.rowid, c.at); err == .Missing {
				missing += 1
				continue
			} else if err != .None {
				break
			}
			if !sq.is_file(r.mode) {
				continue
			}
			size, mtime = r.size, r.mtime
			if e, err = sq.entry(&db, &c, entry_buf[:]); err != .None {
				break
			}
		}
		if missing > 0 || it.missing > 0 {
			continue // the output is no use now; only look for what's missing
		}
		if !room(&w, 20 + len(e.name.b)) {
			return status(.Too_Large)
		}
		put(&w, u64(len(e.name.b)), 4)
		put(&w, u64(size), 8)
		put(&w, u64(mtime), 8)
		w.n += copy(w.buf[w.n:], e.name.b)
	}
	if err != .None {
		return failed(&db, err)
	}
	if missing > 0 || it.missing > 0 {
		return status(.Incomplete)
	}
	return result(w.buf[:w.n])
}

// find looks up the row of the regular file named by the first key_size
// bytes at key_ptr.
find :: proc "contextless" (db: ^sq.DB, a: sq.Archive, key_size: u32) -> (r: Row, found: bool, err: sq.Error) {
	if key_size == 0 || key_size > NAME_CAP {
		return
	}
	rowid: i64
	if rowid, found, err = sq.find_name(db, a.index, key_buf[:key_size], entry_buf[:]); err != .None || !found {
		return
	}
	if r, err = row(db, a, rowid, 0); err != .None {
		return
	}
	// Directories and symlinks aren't objects.
	return r, sq.is_file(r.mode), .None
}

stat_buf: [24]u8

// stat describes an object without reading it: three little-endian i64s,
// its size, its mtime, and the size of its row as stored, which is about
// how much of the file get will need.
@(export)
stat :: proc "contextless" (key_size: u32) -> u64 {
	if scratch_base == 0 {
		return status(.Not_Open)
	}
	db, a, err := start()
	if err != .None {
		return failed(&db, err)
	}
	r, found, ferr := find(&db, a, key_size)
	if ferr != .None {
		return failed(&db, ferr)
	}
	if !found {
		return status(.No_Such_Key)
	}
	w := Writer{buf = stat_buf[:]}
	put(&w, u64(r.size), 8)
	put(&w, u64(r.mtime), 8)
	put(&w, u64(r.cell.size), 8)
	return result(stat_buf[:])
}

// get returns an object's bytes, inflated if sqlite3 -A stored it
// zlib-compressed.
@(export)
get :: proc "contextless" (key_size: u32) -> u64 {
	if scratch_base == 0 {
		return status(.Not_Open)
	}
	db, a, err := start()
	if err != .None {
		return failed(&db, err)
	}
	r, found, ferr := find(&db, a, key_size)
	if ferr != .None {
		return failed(&db, ferr)
	}
	if !found {
		return status(.No_Such_Key)
	}
	if r.cell.size > OBJECT_CAP || r.size > OBJECT_CAP {
		return status(.Too_Large)
	}
	buf := reserve(r.cell.size)
	if buf == nil && r.cell.size > 0 {
		return status(.Too_Large)
	}
	if _, err = sq.read(&db, &r.cell, buf); err != .None {
		return failed(&db, err)
	}
	data: sq.Value
	if data, err = sq.column(buf, r.cell.size, 4); err != .None {
		return failed(&db, sq.fail(&db, r.cell.at, err))
	}
	if data.kind != .Blob && data.kind != .Text && data.kind != .Null {
		return failed(&db, sq.fail(&db, r.cell.at, .Corrupt))
	}
	// sqlar stores data as is when compressing doesn't make it smaller,
	// so it's compressed exactly when it's shorter than sz.
	stored := i64(len(data.b))
	if stored == r.size {
		return result(data.b)
	}
	if stored > r.size {
		return failed(&db, sq.fail(&db, r.cell.at, .Corrupt))
	}
	both := reserve(r.cell.size + int(r.size))
	if both == nil {
		return status(.Too_Large)
	}
	out := both[r.cell.size:]
	if !zlib.inflate_zlib(data.b, out) {
		error_at = r.cell.at
		return status(.Bad_Zlib)
	}
	return result(out)
}
