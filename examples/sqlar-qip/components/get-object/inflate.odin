package get_object

// A zlib (RFC 1950) and DEFLATE (RFC 1951) decoder, after Mark Adler's
// puff.c: canonical Huffman codes decoded a bit at a time. It's small and
// easy to check rather than fast. Every loop consumes input or output, so
// a hostile stream ends with an error rather than running on.

MAXBITS :: 15
MAXLCODES :: 286
MAXDCODES :: 30
FIXLCODES :: 288

Inflate :: struct {
	src:    []u8,
	ip:     int,
	out:    []u8,
	op:     int,
	bitbuf: u32,
	bitcnt: u32,
	bad:    bool, // ran out of input
}

Huffman :: struct {
	count:  [MAXBITS + 1]u16, // codes of each length
	symbol: [FIXLCODES]u16,   // symbols in canonical order
}

bits :: proc "contextless" (s: ^Inflate, need: u32) -> int {
	val := s.bitbuf
	for s.bitcnt < need {
		if s.ip >= len(s.src) {
			s.bad = true
			return 0
		}
		val |= u32(s.src[s.ip]) << s.bitcnt
		s.ip += 1
		s.bitcnt += 8
	}
	s.bitbuf = val >> need
	s.bitcnt -= need
	return int(val & ((u32(1) << need) - 1))
}

decode :: proc "contextless" (s: ^Inflate, h: ^Huffman) -> int {
	code, first, index := 0, 0, 0
	for l in 1 ..= MAXBITS {
		code |= bits(s, 1)
		if s.bad {
			return -1
		}
		count := int(h.count[l])
		if code - count < first {
			return int(h.symbol[index + code - first])
		}
		index += count
		first = (first + count) << 1
		code <<= 1
	}
	return -1
}

// construct builds h from code lengths. It returns 0 for a complete code,
// more for an incomplete one and less for an over-subscribed one.
construct :: proc "contextless" (h: ^Huffman, length: []u16) -> int {
	h.count = {}
	for l in length {
		h.count[l] += 1
	}
	if int(h.count[0]) == len(length) {
		return 0
	}
	left := 1
	for l in 1 ..= MAXBITS {
		left = (left << 1) - int(h.count[l])
		if left < 0 {
			return left
		}
	}
	offs: [MAXBITS + 1]u16
	for l in 1 ..< MAXBITS {
		offs[l + 1] = offs[l] + h.count[l]
	}
	for l, sym in length {
		if l != 0 {
			h.symbol[offs[l]] = u16(sym)
			offs[l] += 1
		}
	}
	return left
}

LBASE := [29]u16{3, 4, 5, 6, 7, 8, 9, 10, 11, 13, 15, 17, 19, 23, 27, 31, 35, 43, 51, 59, 67, 83, 99, 115, 131, 163, 195, 227, 258}
LEXT := [29]u8{0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 4, 4, 5, 5, 5, 5, 0}
DBASE := [30]u16{1, 2, 3, 4, 5, 7, 9, 13, 17, 25, 33, 49, 65, 97, 129, 193, 257, 385, 513, 769, 1025, 1537, 2049, 3073, 4097, 6145, 8193, 12289, 16385, 24577}
DEXT := [30]u8{0, 0, 0, 0, 1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 6, 7, 7, 8, 8, 9, 9, 10, 10, 11, 11, 12, 12, 13, 13}
ORDER := [19]u8{16, 17, 18, 0, 8, 7, 9, 6, 10, 5, 11, 4, 12, 3, 13, 2, 14, 1, 15}

codes :: proc "contextless" (s: ^Inflate, lencode, distcode: ^Huffman) -> bool {
	for {
		sym := decode(s, lencode)
		if sym < 0 {
			return false
		}
		if sym < 256 {
			if s.op >= len(s.out) {
				return false
			}
			s.out[s.op] = u8(sym)
			s.op += 1
			continue
		}
		if sym == 256 {
			return true
		}
		sym -= 257
		if sym >= 29 {
			return false
		}
		n := int(LBASE[sym]) + bits(s, u32(LEXT[sym]))
		d := decode(s, distcode)
		if s.bad || d < 0 || d >= 30 {
			return false
		}
		dist := int(DBASE[d]) + bits(s, u32(DEXT[d]))
		if s.bad || dist > s.op || n > len(s.out) - s.op {
			return false
		}
		for _ in 0 ..< n {
			s.out[s.op] = s.out[s.op - dist]
			s.op += 1
		}
	}
}

stored :: proc "contextless" (s: ^Inflate) -> bool {
	s.bitbuf, s.bitcnt = 0, 0 // to a byte boundary
	if len(s.src) - s.ip < 4 {
		return false
	}
	n := int(s.src[s.ip]) | int(s.src[s.ip + 1]) << 8
	nn := int(s.src[s.ip + 2]) | int(s.src[s.ip + 3]) << 8
	s.ip += 4
	if n != ~nn & 0xffff || n > len(s.src) - s.ip || n > len(s.out) - s.op {
		return false
	}
	copy(s.out[s.op:], s.src[s.ip:s.ip + n])
	s.ip += n
	s.op += n
	return true
}

fixed :: proc "contextless" (s: ^Inflate) -> bool {
	lengths: [FIXLCODES]u16
	for i in 0 ..< FIXLCODES {
		switch {
		case i < 144: lengths[i] = 8
		case i < 256: lengths[i] = 9
		case i < 280: lengths[i] = 7
		case:         lengths[i] = 8
		}
	}
	lencode, distcode: Huffman
	construct(&lencode, lengths[:])
	for i in 0 ..< MAXDCODES {
		lengths[i] = 5
	}
	construct(&distcode, lengths[:MAXDCODES])
	return codes(s, &lencode, &distcode)
}

dynamic_block :: proc "contextless" (s: ^Inflate) -> bool {
	nlen := bits(s, 5) + 257
	ndist := bits(s, 5) + 1
	ncode := bits(s, 4) + 4
	if s.bad || nlen > MAXLCODES || ndist > MAXDCODES {
		return false
	}
	lengths: [MAXLCODES + MAXDCODES]u16
	for i in 0 ..< ncode {
		lengths[ORDER[i]] = u16(bits(s, 3))
	}
	lencode, distcode: Huffman
	if s.bad || construct(&lencode, lengths[:19]) != 0 {
		return false
	}
	i := 0
	for i < nlen + ndist {
		sym := decode(s, &lencode)
		if sym < 0 {
			return false
		}
		if sym < 16 {
			lengths[i] = u16(sym)
			i += 1
			continue
		}
		l: u16
		rep: int
		switch sym {
		case 16:
			if i == 0 {
				return false
			}
			l, rep = lengths[i - 1], 3 + bits(s, 2)
		case 17:
			rep = 3 + bits(s, 3)
		case:
			rep = 11 + bits(s, 7)
		}
		if s.bad || rep > nlen + ndist - i {
			return false
		}
		for _ in 0 ..< rep {
			lengths[i] = l
			i += 1
		}
	}
	if lengths[256] == 0 {
		return false // no end-of-block code
	}
	// An incomplete code is allowed only when it has a single code.
	if e := construct(&lencode, lengths[:nlen]); e < 0 || (e > 0 && nlen - int(lencode.count[0]) != 1) {
		return false
	}
	if e := construct(&distcode, lengths[nlen:nlen + ndist]); e < 0 || (e > 0 && ndist - int(distcode.count[0]) != 1) {
		return false
	}
	return codes(s, &lencode, &distcode)
}

adler32 :: proc "contextless" (b: []u8) -> u32 {
	a, s := u32(1), u32(0)
	i := 0
	for i < len(b) {
		end := min(i + 5552, len(b)) // the most before the sums can overflow
		for c in b[i:end] {
			a += u32(c)
			s += a
		}
		a %= 65521
		s %= 65521
		i = end
	}
	return s << 16 | a
}

// inflate_zlib decodes a zlib stream, as sqlite3 -A writes with
// compress(), that must hold exactly len(dst) bytes.
inflate_zlib :: proc "contextless" (src, dst: []u8) -> bool {
	if len(src) < 6 {
		return false
	}
	cmf, flg := src[0], src[1]
	if cmf & 0x0f != 8 || cmf >> 4 > 7 || (int(cmf) << 8 | int(flg)) % 31 != 0 || flg & 0x20 != 0 {
		return false // not deflate, a window over 32 KiB, a bad check or a preset dictionary
	}
	s := Inflate{src = src, ip = 2, out = dst}
	for {
		last := bits(&s, 1)
		kind := bits(&s, 2)
		if s.bad {
			return false
		}
		ok: bool
		switch kind {
		case 0: ok = stored(&s)
		case 1: ok = fixed(&s)
		case 2: ok = dynamic_block(&s)
		}
		if !ok {
			return false
		}
		if last == 1 {
			break
		}
	}
	if s.op != len(dst) || len(src) - s.ip < 4 {
		return false
	}
	sum := u32(src[s.ip]) << 24 | u32(src[s.ip + 1]) << 16 | u32(src[s.ip + 2]) << 8 | u32(src[s.ip + 3])
	return sum == adler32(dst)
}
