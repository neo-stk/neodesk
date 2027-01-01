package pdfdoc

import (
	"encoding/binary"
	"errors"
	"maps"
	"slices"
)

// subsetTables are the tables a TrueType font embedded in a PDF keeps;
// the rest (GSUB, GPOS, names) only the shaping needed. The cmap is an
// empty one.
var subsetTables = []string{"cvt ", "fpgm", "glyf", "head", "hhea", "hmtx", "loca", "maxp", "prep", "OS/2", "post"}

// subsetTTF is a TrueType font with the outlines and widths of the glyphs
// in keep (and the glyphs they are built from) and none of the others.
// Glyph ids stay as they were, so a document can name a glyph by its id
// in the full font.
func subsetTTF(data []byte, keep map[uint16]bool) ([]byte, error) {
	tables, err := tableDirectory(data)
	if err != nil {
		return nil, err
	}
	head, maxp, hhea, loca, glyf, hmtx := tables["head"], tables["maxp"], tables["hhea"], tables["loca"], tables["glyf"], tables["hmtx"]
	if len(head) < 54 || len(maxp) < 6 || len(hhea) < 36 || loca == nil || glyf == nil || hmtx == nil {
		return nil, errors.New("not a TrueType font with outlines")
	}
	numGlyphs := int(binary.BigEndian.Uint16(maxp[4:]))
	longLoca := binary.BigEndian.Uint16(head[50:]) == 1
	offset := func(gid int) (int, int, bool) {
		if gid < 0 || gid >= numGlyphs {
			return 0, 0, false
		}
		var start, end int
		if longLoca {
			if len(loca) < 4*(gid+2) {
				return 0, 0, false
			}
			start, end = int(binary.BigEndian.Uint32(loca[4*gid:])), int(binary.BigEndian.Uint32(loca[4*gid+4:]))
		} else {
			if len(loca) < 2*(gid+2) {
				return 0, 0, false
			}
			start, end = 2*int(binary.BigEndian.Uint16(loca[2*gid:])), 2*int(binary.BigEndian.Uint16(loca[2*gid+2:]))
		}
		if start > end || end > len(glyf) {
			return 0, 0, false
		}
		return start, end, true
	}

	// The glyphs to keep: .notdef, the ones asked for and the parts of
	// composite glyphs.
	kept := map[int]bool{0: true}
	queue := []int{0}
	for gid := range keep {
		if !kept[int(gid)] {
			kept[int(gid)] = true
			queue = append(queue, int(gid))
		}
	}
	for len(queue) > 0 {
		gid := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		start, end, ok := offset(gid)
		if !ok || end-start < 10 || int16(binary.BigEndian.Uint16(glyf[start:])) >= 0 {
			continue
		}
		for _, part := range components(glyf[start:end]) {
			if !kept[part] {
				kept[part] = true
				queue = append(queue, part)
			}
		}
	}

	newGlyf := make([]byte, 0, 1024)
	newLoca := make([]byte, 4*(numGlyphs+1))
	for gid := 0; gid < numGlyphs; gid++ {
		binary.BigEndian.PutUint32(newLoca[4*gid:], uint32(len(newGlyf)))
		if !kept[gid] {
			continue
		}
		if start, end, ok := offset(gid); ok {
			newGlyf = append(newGlyf, glyf[start:end]...)
			for len(newGlyf)%4 != 0 {
				newGlyf = append(newGlyf, 0)
			}
		}
	}
	binary.BigEndian.PutUint32(newLoca[4*numGlyphs:], uint32(len(newGlyf)))

	// widths of glyphs left out are 0: the table keeps its size and packs
	// to almost nothing
	newHmtx := append([]byte(nil), hmtx...)
	metrics := int(binary.BigEndian.Uint16(hhea[34:]))
	for gid := 0; gid < numGlyphs; gid++ {
		if kept[gid] {
			continue
		}
		if gid < metrics {
			if 4*gid+4 <= len(newHmtx) {
				copy(newHmtx[4*gid:4*gid+4], []byte{0, 0, 0, 0})
			}
		} else if at := 4*metrics + 2*(gid-metrics); at+2 <= len(newHmtx) {
			copy(newHmtx[at:at+2], []byte{0, 0})
		}
	}

	newHead := append([]byte(nil), head...)
	binary.BigEndian.PutUint16(newHead[50:], 1) // long loca
	binary.BigEndian.PutUint32(newHead[8:], 0)  // checkSumAdjustment, set below
	out := map[string][]byte{"glyf": newGlyf, "loca": newLoca, "hmtx": newHmtx, "head": newHead, "cmap": emptyCmap}
	for _, tag := range subsetTables {
		if _, done := out[tag]; !done && tables[tag] != nil {
			out[tag] = tables[tag]
		}
	}
	return writeFont(out), nil
}

// emptyCmap is a cmap that maps no character: the document names glyphs
// by id, but font readers want the table.
var emptyCmap = []byte{
	0, 0, 0, 1, // version, one encoding
	0, 3, 0, 1, 0, 0, 0, 12, // Windows Unicode BMP, at 12
	0, 4, 0, 24, 0, 0, // format 4, 24 bytes, language
	0, 2, 0, 2, 0, 0, 0, 0, // one segment
	0xff, 0xff, 0, 0, // end code, pad
	0xff, 0xff, 0, 1, 0, 0, // start code, delta, range offset
}

// tableDirectory reads the tables of a TrueType file.
func tableDirectory(data []byte) (map[string][]byte, error) {
	if len(data) < 12 {
		return nil, errors.New("font file too short")
	}
	n := int(binary.BigEndian.Uint16(data[4:]))
	if len(data) < 12+16*n {
		return nil, errors.New("font table directory cut short")
	}
	tables := map[string][]byte{}
	for i := 0; i < n; i++ {
		rec := data[12+16*i:]
		off, length := int(binary.BigEndian.Uint32(rec[8:])), int(binary.BigEndian.Uint32(rec[12:]))
		if off < 0 || length < 0 || off+length > len(data) {
			return nil, errors.New("font table outside the file")
		}
		tables[string(rec[:4])] = data[off : off+length]
	}
	return tables, nil
}

// components are the glyph ids a composite glyph is built from.
func components(g []byte) []int {
	const (
		argsAreWords   = 0x0001
		haveScale      = 0x0008
		moreComponents = 0x0020
		haveXYScale    = 0x0040
		haveTwoByTwo   = 0x0080
	)
	var out []int
	at := 10
	for at+4 <= len(g) {
		flags := binary.BigEndian.Uint16(g[at:])
		out = append(out, int(binary.BigEndian.Uint16(g[at+2:])))
		at += 4
		if flags&argsAreWords != 0 {
			at += 4
		} else {
			at += 2
		}
		switch {
		case flags&haveScale != 0:
			at += 2
		case flags&haveXYScale != 0:
			at += 4
		case flags&haveTwoByTwo != 0:
			at += 8
		}
		if flags&moreComponents == 0 {
			break
		}
	}
	return out
}

// writeFont writes tables as a TrueType file, with their checksums and the
// file's in head.
func writeFont(tables map[string][]byte) []byte {
	tags := slices.Sorted(maps.Keys(tables))
	n := len(tags)
	searchRange, selector := 1, 0
	for searchRange*2 <= n {
		searchRange *= 2
		selector++
	}
	out := make([]byte, 12+16*n)
	binary.BigEndian.PutUint32(out, 0x00010000)
	binary.BigEndian.PutUint16(out[4:], uint16(n))
	binary.BigEndian.PutUint16(out[6:], uint16(searchRange*16))
	binary.BigEndian.PutUint16(out[8:], uint16(selector))
	binary.BigEndian.PutUint16(out[10:], uint16(n*16-searchRange*16))
	headAt := -1
	for i, tag := range tags {
		data := tables[tag]
		rec := out[12+16*i:]
		copy(rec, tag)
		binary.BigEndian.PutUint32(rec[4:], checksum(data))
		binary.BigEndian.PutUint32(rec[8:], uint32(len(out)))
		binary.BigEndian.PutUint32(rec[12:], uint32(len(data)))
		if tag == "head" {
			headAt = len(out)
		}
		out = append(out, data...)
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
	}
	if headAt >= 0 {
		binary.BigEndian.PutUint32(out[headAt+8:], 0xB1B0AFBA-checksum(out))
	}
	return out
}

func checksum(data []byte) uint32 {
	var sum uint32
	for i := 0; i < len(data); i += 4 {
		var word [4]byte
		copy(word[:], data[i:])
		sum += binary.BigEndian.Uint32(word[:])
	}
	return sum
}
