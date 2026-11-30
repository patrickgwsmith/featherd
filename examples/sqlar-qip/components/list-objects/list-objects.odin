// list-objects lists the objects in a SQLite Archive, the way featherd
// lists a bucket: every regular file, sorted by name in byte order.
// Directory and symlink entries aren't objects and are left out.
//
// Input is the whole database file. Output is tab-separated values with a
// header line:
//
//	name	size	mtime
//	css/site.css	18	1793000000
//
// size is the object's uncompressed size in bytes (sqlar.sz) and mtime its
// last write in Unix seconds. A tab, line feed, carriage return or
// backslash in a name is written as \t, \n, \r or \\.
package list_objects

import "base:intrinsics"
import sq "../sqlite"

INPUT_CAP :: 64 << 20
OUTPUT_CAP :: 16 << 20
// The longest name it reads. featherd's keys are at most 1,024 bytes.
NAME_CAP :: 64 << 10

input_buf: [INPUT_CAP]u8
output_buf: [OUTPUT_CAP]u8
entry_buf: [NAME_CAP + 64]u8
row_buf: [NAME_CAP + 64]u8

INPUT_TYPE :: "application/vnd.sqlite3"
OUTPUT_TYPE :: "text/tab-separated-values"
input_type: [len(INPUT_TYPE)]u8 = INPUT_TYPE
output_type: [len(OUTPUT_TYPE)]u8 = OUTPUT_TYPE

@(export) input_ptr :: proc "contextless" () -> u32 { return u32(uintptr(&input_buf[0])) }
@(export) input_bytes_cap :: proc "contextless" () -> u32 { return INPUT_CAP }
@(export) input_content_type_ptr :: proc "contextless" () -> u32 { return u32(uintptr(&input_type[0])) }
@(export) input_content_type_size :: proc "contextless" () -> u32 { return len(INPUT_TYPE) }
@(export) output_utf8_cap :: proc "contextless" () -> u32 { return OUTPUT_CAP }
@(export) output_content_type_ptr :: proc "contextless" () -> u32 { return u32(uintptr(&output_type[0])) }
@(export) output_content_type_size :: proc "contextless" () -> u32 { return len(OUTPUT_TYPE) }

// Failure modes, reported with the offset in the file where they apply.
Failure :: enum u32 {
	Not_SQLite  = 0,
	Unsupported = 1, // UTF-16, or a sqlar table SQLite's shell wouldn't make
	Corrupt     = 2,
	No_Archive  = 3, // the database has no sqlar table
	Too_Large   = 4, // a name over 64 KiB, or a listing over 16 MiB
	Not_UTF8    = 5, // a name that isn't UTF-8 text
}
@(export) failure_modes_per_input_offset :: proc "contextless" () -> u32 { return len(Failure) }

input_size_now: int

reject :: proc "contextless" (offset: int, mode: Failure) -> u64 {
	off := u64(clamp(offset, 0, input_size_now))
	return (u64(1) << 63) | (off * len(Failure) + u64(mode))
}

failure :: proc "contextless" (e: sq.Error) -> Failure {
	#partial switch e {
	case .Not_SQLite:  return .Not_SQLite
	case .Unsupported: return .Unsupported
	case .No_Archive:  return .No_Archive
	case .Too_Large:   return .Too_Large
	}
	return .Corrupt
}

Writer :: struct {
	buf:      []u8,
	n:        int,
	overflow: bool,
}

write_byte :: proc "contextless" (w: ^Writer, c: u8) {
	if w.n >= len(w.buf) {
		w.overflow = true
		return
	}
	w.buf[w.n] = c
	w.n += 1
}

write_string :: proc "contextless" (w: ^Writer, s: string) {
	for i in 0 ..< len(s) {
		write_byte(w, s[i])
	}
}

write_int :: proc "contextless" (w: ^Writer, v: i64) {
	digits: [20]u8
	u := u64(v)
	if v < 0 {
		write_byte(w, '-')
		u = u64(-(v + 1)) + 1 // -min(i64) doesn't fit
	}
	n := 0
	for {
		digits[n] = u8('0' + u % 10)
		n += 1
		u /= 10
		if u == 0 {
			break
		}
	}
	for n > 0 {
		n -= 1
		write_byte(w, digits[n])
	}
}

write_field :: proc "contextless" (w: ^Writer, b: []u8) {
	for c in b {
		switch c {
		case '\t': write_string(w, `\t`)
		case '\n': write_string(w, `\n`)
		case '\r': write_string(w, `\r`)
		case '\\': write_string(w, `\\`)
		case:      write_byte(w, c)
		}
	}
}

// valid_utf8 accepts what Go's utf8.Valid does: no overlong forms, no
// surrogates, nothing past U+10FFFF.
valid_utf8 :: proc "contextless" (b: []u8) -> bool {
	i := 0
	for i < len(b) {
		c := b[i]
		if c < 0x80 {
			i += 1
			continue
		}
		n, lo, hi := 0, u8(0x80), u8(0xbf)
		switch {
		case c >= 0xc2 && c <= 0xdf: n = 1
		case c == 0xe0:              n, lo = 2, 0xa0
		case c == 0xed:              n, hi = 2, 0x9f
		case c >= 0xe1 && c <= 0xef: n = 2
		case c == 0xf0:              n, lo = 3, 0x90
		case c == 0xf4:              n, hi = 3, 0x8f
		case c >= 0xf1 && c <= 0xf3: n = 3
		case:                        return false
		}
		if i + n >= len(b) {
			return false
		}
		if b[i + 1] < lo || b[i + 1] > hi {
			return false
		}
		for j in 2 ..= n {
			if b[i + j] < 0x80 || b[i + j] > 0xbf {
				return false
			}
		}
		i += n + 1
	}
	return true
}

@(export)
render :: proc "contextless" (input_size: u32) -> u64 {
	if input_size > INPUT_CAP {
		intrinsics.trap()
	}
	input_size_now = int(input_size)
	db, err := sq.open(input_buf[:input_size])
	if err != .None {
		return reject(db.err_at, failure(err))
	}
	a: sq.Archive
	if a, err = sq.find_archive(&db, row_buf[:]); err != .None {
		return reject(db.err_at, failure(err))
	}

	w := Writer{buf = output_buf[:]}
	write_string(&w, "name\tsize\tmtime\n")
	// The PRIMARY KEY index holds the names in order, so walking it sorts
	// the listing. Each row's mode, mtime and sz come from the table.
	it: sq.Iter
	if err = sq.iter(&it, &db, a.index, 0); err != .None {
		return reject(db.err_at, failure(err))
	}
	if !it.index {
		return reject(db.err_at, .Corrupt)
	}
	for {
		c: sq.Cell
		ok: bool
		if c, ok, err = sq.next(&it); !ok {
			break
		}
		e: sq.Entry
		if e, err = sq.entry(&db, &c, entry_buf[:]); err != .None {
			break
		}
		row: sq.Cell
		if row, err = sq.find_row(&db, a.table, e.rowid, c.at); err != .None {
			break
		}
		n: int
		if n, err = sq.read(&db, &row, row_buf[:]); err != .None {
			break
		}
		buf := row_buf[:n]
		// Columns: name, mode, mtime, sz, data.
		cols: [4]sq.Value
		for i in 1 ..< 4 {
			if cols[i], err = sq.column(buf, row.size, i); err != .None {
				db.err_at = row.at
				break
			}
		}
		if err != .None {
			break
		}
		if !sq.is_file(cols[1]) {
			continue
		}
		if e.name.kind != .Text && e.name.kind != .Blob {
			continue // featherd can't name it either
		}
		if !valid_utf8(e.name.b) {
			return reject(c.at, .Not_UTF8)
		}
		mtime, _ := sq.as_int(cols[2])
		size, sok := sq.as_int(cols[3])
		if !sok {
			return reject(row.at, .Corrupt)
		}
		write_field(&w, e.name.b)
		write_byte(&w, '\t')
		write_int(&w, size)
		write_byte(&w, '\t')
		write_int(&w, mtime)
		write_byte(&w, '\n')
		if w.overflow {
			return reject(input_size_now, .Too_Large)
		}
	}
	if err != .None {
		return reject(db.err_at, failure(err))
	}
	return (u64(uintptr(&output_buf[0])) << 32) | u64(w.n)
}
