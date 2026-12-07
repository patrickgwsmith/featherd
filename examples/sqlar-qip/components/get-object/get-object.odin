// get-object reads one object from a SQLite Archive, the way featherd
// serves GetObject: a regular file by its exact name, inflated if
// sqlite3 -A stored it zlib-compressed.
//
// Uniforms are numbers only, so the key arrives with the archive as
// multipart/form-data, in QIP's canonical form with the boundary
// uuid-00000000-0000-0000-0000-000000000000:
//
//	key      the object's name, as UTF-8 text
//	archive  the whole database file
//
// A missing key, or one naming a directory or symlink, is a rejection
// (No_Such_Key) at the key's offset. Output is the object's bytes.
package get_object

import "base:intrinsics"
import sq "../sqlite"
import "../zlib"

INPUT_CAP :: 64 << 20
OUTPUT_CAP :: 64 << 20
NAME_CAP :: 64 << 10

input_buf: [INPUT_CAP]u8
// The row as stored, put back together from its overflow pages. An
// uncompressed object is returned in place.
row_buf: [INPUT_CAP]u8
// The inflated object, for one stored compressed.
output_buf: [OUTPUT_CAP]u8
entry_buf: [NAME_CAP + 64]u8

INPUT_TYPE :: "multipart/form-data;boundary=uuid-00000000-0000-0000-0000-000000000000"
OUTPUT_TYPE :: "application/octet-stream"
input_type: [len(INPUT_TYPE)]u8 = INPUT_TYPE
output_type: [len(OUTPUT_TYPE)]u8 = OUTPUT_TYPE

@(export) input_ptr :: proc "contextless" () -> u32 { return u32(uintptr(&input_buf[0])) }
@(export) input_bytes_cap :: proc "contextless" () -> u32 { return INPUT_CAP }
@(export) input_content_type_ptr :: proc "contextless" () -> u32 { return u32(uintptr(&input_type[0])) }
@(export) input_content_type_size :: proc "contextless" () -> u32 { return len(INPUT_TYPE) }
@(export) output_bytes_cap :: proc "contextless" () -> u32 { return OUTPUT_CAP }
@(export) output_content_type_ptr :: proc "contextless" () -> u32 { return u32(uintptr(&output_type[0])) }
@(export) output_content_type_size :: proc "contextless" () -> u32 { return len(OUTPUT_TYPE) }

// Failure modes, reported with an offset in the input. Errors in the
// database are at their offset in the file plus the archive part's offset.
Failure :: enum u32 {
	Malformed_Form = 0, // not the canonical form, or a missing, repeated or unknown field
	Not_SQLite     = 1,
	Unsupported    = 2, // UTF-16, or a sqlar table SQLite's shell wouldn't make
	Corrupt        = 3,
	No_Archive     = 4, // the database has no sqlar table
	Too_Large      = 5, // a key over 64 KiB, or an object over 64 MiB
	No_Such_Key    = 6,
	Bad_Zlib       = 7, // compressed data that doesn't inflate to its size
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

result :: proc "contextless" (b: []u8) -> u64 {
	if len(b) == 0 {
		return u64(uintptr(&output_buf[0])) << 32
	}
	return (u64(uintptr(&b[0])) << 32) | u64(len(b))
}

DELIM :: "--uuid-00000000-0000-0000-0000-000000000000"

has_prefix :: proc "contextless" (b: []u8, s: string) -> bool {
	return len(b) >= len(s) && string(b[:len(s)]) == s
}

index :: proc "contextless" (b: []u8, s: string) -> int {
	if len(s) == 0 || len(b) < len(s) {
		return -1
	}
	first := s[0]
	for i in 0 ..= len(b) - len(s) {
		if b[i] == first && string(b[i:i + len(s)]) == s {
			return i
		}
	}
	return -1
}

// field_name reads name="…" from a part's Content-Disposition header.
field_name :: proc "contextless" (headers: []u8) -> (name: []u8, ok: bool) {
	at := index(headers, `; name="`)
	if at < 0 {
		return
	}
	rest := headers[at + len(`; name="`):]
	end := index(rest, `"`)
	if end < 0 {
		return
	}
	return rest[:end], true
}

Form :: struct {
	key, archive:       []u8,
	key_at, archive_at: int,
	have_key:           bool,
	have_archive:       bool,
}

// parse_form splits the input into its parts. It returns the offset of
// the first problem, or -1.
parse_form :: proc "contextless" (input: []u8) -> (f: Form, bad: int) {
	if !has_prefix(input, DELIM + "\r\n") {
		return f, 0
	}
	pos := len(DELIM) + 2
	for {
		hend := index(input[pos:], "\r\n\r\n")
		if hend < 0 {
			return f, pos
		}
		name, ok := field_name(input[pos:pos + hend])
		if !ok {
			return f, pos
		}
		body_at := pos + hend + 4
		end := index(input[body_at:], "\r\n" + DELIM)
		if end < 0 {
			return f, body_at
		}
		body := input[body_at:body_at + end]
		switch string(name) {
		case "key":
			if f.have_key {
				return f, pos
			}
			f.key, f.key_at, f.have_key = body, body_at, true
		case "archive":
			if f.have_archive {
				return f, pos
			}
			f.archive, f.archive_at, f.have_archive = body, body_at, true
		case:
			return f, pos
		}
		after := body_at + end + 2 + len(DELIM)
		if has_prefix(input[after:], "--") {
			break
		}
		if !has_prefix(input[after:], "\r\n") {
			return f, after
		}
		pos = after + 2
	}
	if !f.have_key || len(f.key) == 0 {
		return f, f.key_at
	}
	if !f.have_archive {
		return f, len(input)
	}
	return f, -1
}

@(export)
render :: proc "contextless" (input_size: u32) -> u64 {
	if input_size > INPUT_CAP {
		intrinsics.trap()
	}
	input_size_now = int(input_size)
	f, bad := parse_form(input_buf[:input_size])
	if bad >= 0 {
		return reject(bad, .Malformed_Form)
	}
	if len(f.key) > NAME_CAP {
		return reject(f.key_at, .Too_Large)
	}

	db, err := sq.open(f.archive)
	if err != .None {
		return reject(f.archive_at + db.err_at, failure(err))
	}
	a: sq.Archive
	if a, err = sq.find_archive(&db, entry_buf[:]); err != .None {
		return reject(f.archive_at + db.err_at, failure(err))
	}
	rowid: i64
	found: bool
	if rowid, found, err = sq.find_name(&db, a.index, f.key, entry_buf[:]); err != .None {
		return reject(f.archive_at + db.err_at, failure(err))
	}
	if !found {
		return reject(f.key_at, .No_Such_Key)
	}
	row: sq.Cell
	if row, err = sq.find_row(&db, a.table, rowid, 0); err != .None {
		return reject(f.archive_at + db.err_at, failure(err))
	}
	if row.size > len(row_buf) {
		return reject(f.archive_at + row.at, .Too_Large)
	}
	n: int
	if n, err = sq.read(&db, &row, row_buf[:]); err != .None {
		return reject(f.archive_at + db.err_at, failure(err))
	}
	buf := row_buf[:n]
	// Columns: name, mode, mtime, sz, data.
	cols: [5]sq.Value
	for i in 1 ..< 5 {
		if cols[i], err = sq.column(buf, row.size, i); err != .None {
			return reject(f.archive_at + row.at, failure(err))
		}
	}
	if !sq.is_file(cols[1]) {
		return reject(f.key_at, .No_Such_Key) // a directory or symlink
	}
	size, ok := sq.as_int(cols[3])
	data := cols[4]
	if !ok || size < 0 || (data.kind != .Blob && data.kind != .Text && data.kind != .Null) {
		return reject(f.archive_at + row.at, .Corrupt)
	}
	// sqlar stores data as is when compressing doesn't make it smaller,
	// so it's compressed exactly when it's shorter than sz.
	switch {
	case i64(len(data.b)) == size:
		return result(data.b)
	case i64(len(data.b)) > size:
		return reject(f.archive_at + row.at, .Corrupt)
	case size > OUTPUT_CAP:
		return reject(f.archive_at + row.at, .Too_Large)
	}
	out := output_buf[:size]
	if !zlib.inflate_zlib(data.b, out) {
		return reject(f.archive_at + row.at, .Bad_Zlib)
	}
	return result(out)
}
