package recordings

import (
	"encoding/binary"
	"math"
	"math/bits"
	"slices"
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

// webmInfo is the Info element of a WebM file's segment, as offsets into the
// start of the file.
type webmInfo struct {
	// size is where the element's size field starts, data where what it
	// holds does
	start, size, data, end int
	// scale is the timecode scale, in nanoseconds
	scale uint64
	// duration is where the value of the Duration starts, -1 without one,
	// and width its bytes
	duration, width int
	// sizeKnown says the segment names its size, seekHead that a SeekHead
	// stands before Info
	sizeKnown, seekHead bool
}

// findWebMInfo finds the segment's Info in the start of a WebM file. ok is
// false when the whole of it isn't there before the first Cluster, or when
// something on the way is no WebM.
func findWebMInfo(b []byte) (info webmInfo, ok bool) {
	id, p, ok := readID(b, 0)
	if !ok || id != ebmlHeaderID {
		return info, false
	}
	size, unknown, p, ok := readSize(b, p)
	if !ok || unknown || p+int(size) > len(b) {
		return info, false
	}
	id, p, ok = readID(b, p+int(size))
	if !ok || id != segmentID {
		return info, false
	}
	_, unknown, p, ok = readSize(b, p)
	if !ok {
		return info, false
	}
	info.sizeKnown = !unknown
	for p < len(b) {
		id, q, ok := readID(b, p)
		if !ok {
			return info, false
		}
		size, unknown, data, ok := readSize(b, q)
		if !ok || unknown || id == clusterID {
			return info, false
		}
		end := data + int(size)
		if id == infoID {
			info.start, info.size, info.data, info.end = p, q, data, end
			return info, end <= len(b) && info.readMembers(b)
		}
		info.seekHead = info.seekHead || id == seekHeadID
		p = end
	}
	return info, false
}

// readMembers reads the timecode scale and the Duration.
func (info *webmInfo) readMembers(b []byte) bool {
	info.scale, info.duration = 1000000, -1
	for p := info.data; p < info.end; {
		id, q, ok := readID(b, p)
		if !ok {
			return false
		}
		size, unknown, data, ok := readSize(b, q)
		if !ok || unknown || data+int(size) > info.end {
			return false
		}
		switch id {
		case durationID:
			info.duration, info.width = data, int(size)
		case timecodeScaleID:
			info.scale = 0
			for _, c := range b[data : data+int(size)] {
				info.scale = info.scale<<8 | uint64(c)
			}
		}
		p = data + int(size)
	}
	return info.scale != 0
}

// webmWithDuration makes the start of a WebM file with its length in the
// segment's Info: the bytes up to the end of Info, with a Duration
// element added (durationMS in the file's timecode scale). It answers the
// new start and how many bytes of the old file it replaces, or ok false
// when the file isn't one the patch can change safely: Info already has a
// Duration, the segment has a known size or a SeekHead (whose positions
// would move), or Info isn't in the first piece.
func webmWithDuration(first []byte, durationMS float64) (head []byte, replaces int64, ok bool) {
	info, ok := findWebMInfo(first)
	if !ok || info.sizeKnown || info.seekHead || info.duration >= 0 {
		return nil, 0, false
	}
	duration := []byte{0x44, 0x89, 0x88}
	duration = binary.BigEndian.AppendUint64(duration, math.Float64bits(durationMS*1e6/float64(info.scale)))
	size := binary.BigEndian.AppendUint64(nil, uint64(info.end-info.data+len(duration)))
	size[0] = 0x01
	return slices.Concat(first[:info.size], size, first[info.data:info.end], duration), int64(info.end), true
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
	info, ok := findWebMInfo(head)
	if !ok || info.duration < 0 {
		return nil, false
	}
	want := durationMS * 1e6 / float64(info.scale)
	at := head[info.duration:]
	out = slices.Clone(head)
	switch {
	case info.width == 4 && float64(math.Float32frombits(binary.BigEndian.Uint32(at))) >= want,
		info.width == 8 && math.Float64frombits(binary.BigEndian.Uint64(at)) >= want:
		return nil, false // long enough
	case info.width == 4:
		binary.BigEndian.PutUint32(out[info.duration:], math.Float32bits(float32(want)))
	case info.width == 8:
		binary.BigEndian.PutUint64(out[info.duration:], math.Float64bits(want))
	default:
		return nil, false
	}
	return out, true
}
