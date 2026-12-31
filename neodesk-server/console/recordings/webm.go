package recordings

import (
	"encoding/binary"
	"math"
	"math/bits"
)

// EBML element IDs (Matroska, WebM) the length patch needs.
const (
	ebmlHeaderID    = 0x1A45DFA3
	segmentID       = 0x18538067
	seekHeadID      = 0x114D9B74
	infoID          = 0x1549A966
	clusterID       = 0x1F43B675
	durationID      = 0x4489
	timecodeScaleID = 0x2AD7B1
)

// readID reads an element ID (its length marker kept) at p.
func readID(b []byte, p int) (id uint64, next int, ok bool) {
	if p >= len(b) {
		return 0, 0, false
	}
	n := bits.LeadingZeros8(b[p]) + 1
	if n > 4 || p+n > len(b) {
		return 0, 0, false
	}
	for i := 0; i < n; i++ {
		id = id<<8 | uint64(b[p+i])
	}
	return id, p + n, true
}

// readSize reads an element's data size at p; unknown is the size with
// every value bit set (a stream that didn't know its length).
func readSize(b []byte, p int) (size uint64, unknown bool, next int, ok bool) {
	if p >= len(b) {
		return 0, false, 0, false
	}
	n := bits.LeadingZeros8(b[p]) + 1
	if n > 8 || p+n > len(b) {
		return 0, false, 0, false
	}
	size = uint64(b[p]) & (0xFF >> n)
	all := size == uint64(0xFF>>n)
	for i := 1; i < n; i++ {
		size = size<<8 | uint64(b[p+i])
		all = all && b[p+i] == 0xFF
	}
	return size, all, p + n, true
}

// webmWithDuration makes the start of a WebM file with its length in the
// segment's Info: the bytes up to the end of Info, with a Duration
// element added (durationMS in the file's timecode scale). It answers the
// new start and how many bytes of the old file it replaces, or ok false
// when the file isn't one the patch can change safely: Info already has a
// Duration, the segment has a known size or a SeekHead (whose positions
// would move), or Info isn't in the first piece.
func webmWithDuration(first []byte, durationMS float64) (head []byte, replaces int64, ok bool) {
	id, p, ok := readID(first, 0)
	if !ok || id != ebmlHeaderID {
		return nil, 0, false
	}
	size, unknown, p, ok := readSize(first, p)
	if !ok || unknown || p+int(size) > len(first) {
		return nil, 0, false
	}
	p += int(size)
	id, p, ok = readID(first, p)
	if !ok || id != segmentID {
		return nil, 0, false
	}
	_, unknown, p, ok = readSize(first, p)
	if !ok || !unknown {
		return nil, 0, false
	}
	for p < len(first) {
		start := p
		id, q, ok := readID(first, p)
		if !ok {
			return nil, 0, false
		}
		size, unknown, dataStart, ok := readSize(first, q)
		if !ok || unknown {
			return nil, 0, false
		}
		end := dataStart + int(size)
		switch id {
		case seekHeadID, clusterID:
			return nil, 0, false
		case infoID:
			if end > len(first) {
				return nil, 0, false
			}
			scale := uint64(1000000)
			for c := dataStart; c < end; {
				cid, cq, ok := readID(first, c)
				if !ok {
					return nil, 0, false
				}
				csize, cunknown, cdata, ok := readSize(first, cq)
				if !ok || cunknown || cdata+int(csize) > end {
					return nil, 0, false
				}
				switch cid {
				case durationID:
					return nil, 0, false
				case timecodeScaleID:
					scale = 0
					for i := 0; i < int(csize); i++ {
						scale = scale<<8 | uint64(first[cdata+i])
					}
				}
				c = cdata + int(csize)
			}
			if scale == 0 {
				return nil, 0, false
			}
			value := durationMS * 1e6 / float64(scale)
			duration := make([]byte, 11)
			duration[0], duration[1], duration[2] = 0x44, 0x89, 0x88
			binary.BigEndian.PutUint64(duration[3:], math.Float64bits(value))
			newSize := uint64(end-dataStart) + uint64(len(duration))
			sizeField := make([]byte, 8)
			binary.BigEndian.PutUint64(sizeField, newSize)
			sizeField[0] = 0x01
			out := make([]byte, 0, end+len(duration)+8)
			out = append(out, first[:start]...)
			out = append(out, first[start:q]...)
			out = append(out, sizeField...)
			out = append(out, first[dataStart:end]...)
			out = append(out, duration...)
			return out, int64(end), true
		}
		p = end
	}
	return nil, 0, false
}

// webmStretchedDuration answers the start of a WebM file with the Duration
// in its segment's Info set to durationMS where it is shorter, in place
// (same size, so no offset moves). The NeoDesk app's muxer writes the
// time of the last frame as the length, so a session whose picture stood
// still at the end made a video shorter than the session (#665); with the
// session's length a player plays and seeks to the end, on the last
// picture. ok is false when there is nothing to change or the start isn't
// one the patch understands: no Info with a Duration of 4 or 8 bytes
// before the first Cluster.
func webmStretchedDuration(head []byte, durationMS float64) (out []byte, ok bool) {
	id, p, ok := readID(head, 0)
	if !ok || id != ebmlHeaderID {
		return nil, false
	}
	size, unknown, p, ok := readSize(head, p)
	if !ok || unknown || p+int(size) > len(head) {
		return nil, false
	}
	p += int(size)
	id, p, ok = readID(head, p)
	if !ok || id != segmentID {
		return nil, false
	}
	if _, _, p, ok = readSize(head, p); !ok {
		return nil, false
	}
	for p < len(head) {
		id, q, ok := readID(head, p)
		if !ok {
			return nil, false
		}
		size, unknown, dataStart, ok := readSize(head, q)
		if !ok || unknown {
			return nil, false
		}
		end := dataStart + int(size)
		switch id {
		case clusterID:
			return nil, false
		case infoID:
			if end > len(head) {
				return nil, false
			}
			scale, at, width := uint64(1000000), -1, 0
			for c := dataStart; c < end; {
				cid, cq, ok := readID(head, c)
				if !ok {
					return nil, false
				}
				csize, cunknown, cdata, ok := readSize(head, cq)
				if !ok || cunknown || cdata+int(csize) > end {
					return nil, false
				}
				switch cid {
				case durationID:
					at, width = cdata, int(csize)
				case timecodeScaleID:
					scale = 0
					for i := 0; i < int(csize); i++ {
						scale = scale<<8 | uint64(head[cdata+i])
					}
				}
				c = cdata + int(csize)
			}
			if at < 0 || scale == 0 || (width != 4 && width != 8) {
				return nil, false
			}
			want := durationMS * 1e6 / float64(scale)
			out = append([]byte{}, head...)
			if width == 4 {
				if float64(math.Float32frombits(binary.BigEndian.Uint32(head[at:]))) >= want {
					return nil, false
				}
				binary.BigEndian.PutUint32(out[at:], math.Float32bits(float32(want)))
			} else {
				if math.Float64frombits(binary.BigEndian.Uint64(head[at:])) >= want {
					return nil, false
				}
				binary.BigEndian.PutUint64(out[at:], math.Float64bits(want))
			}
			return out, true
		}
		p = end
	}
	return nil, false
}
