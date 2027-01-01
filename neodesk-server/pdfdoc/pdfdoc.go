// Package pdfdoc writes simple PDF documents for people: paragraphs and
// two-column rows of text on A4 or US Letter pages, in any script the
// console's languages are written in. Text is shaped (Arabic joins,
// Devanagari and Thai marks sit where they belong), wrapped at word
// boundaries and laid out right to left for a right-to-left document.
// The fonts are embedded (fonts.go), cut to the glyphs the document
// uses.
package pdfdoc

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/go-text/typesetting/bidi"
	"github.com/go-text/typesetting/di"
	"github.com/go-text/typesetting/font"
	"github.com/go-text/typesetting/language"
	"github.com/go-text/typesetting/shaping"
	"golang.org/x/image/math/fixed"
	xbidi "golang.org/x/text/unicode/bidi"
)

// Paper sizes in points (1/72 inch).
var paperSizes = map[string][2]float64{
	"A4":     {595.28, 841.89},
	"Letter": {612, 792},
}

// Options of a document.
type Options struct {
	// Paper is "A4" or "Letter".
	Paper string
	// Language is the BCP 47 tag of the text ("de", "ar"), for shaping
	// and the document's language.
	Language string
	// RTL lays the document out right to left.
	RTL bool
	// Title is the document's title in its properties.
	Title string
}

// Gray levels of text.
const (
	Black = 0.0
	Gray  = 0.38
)

// Doc is a document being written. Its zero value is not usable; use New.
type Doc struct {
	opts      Options
	fonts     fontmap
	width     float64
	height    float64
	margin    float64
	pages     []*bytes.Buffer
	y         float64 // top of the free space on the last page
	used      []map[uint16]bool
	toUnicode []map[uint16]string
	lang      language.Language
	shaper    shaping.HarfbuzzShaper
	segmenter shaping.Segmenter
	wrapper   shaping.LineWrapper
	bidi      bidi.Paragraph
}

// New starts a document.
func New(opts Options) (*Doc, error) {
	fonts, err := loadFonts()
	if err != nil {
		return nil, err
	}
	size, ok := paperSizes[opts.Paper]
	if !ok {
		size = paperSizes["A4"]
	}
	d := &Doc{
		opts: opts, fonts: fonts, width: size[0], height: size[1], margin: 56,
		used: make([]map[uint16]bool, len(fonts)), toUnicode: make([]map[uint16]string, len(fonts)),
		lang: language.NewLanguage(opts.Language),
	}
	for i := range fonts {
		d.used[i], d.toUnicode[i] = map[uint16]bool{}, map[uint16]string{}
	}
	d.newPage()
	return d, nil
}

func (d *Doc) newPage() {
	d.pages = append(d.pages, &bytes.Buffer{})
	d.y = d.height - d.margin
}

// TextWidth is the width the content of a page has, in points.
func (d *Doc) TextWidth() float64 { return d.width - 2*d.margin }

// line is one shaped line of text.
type line struct {
	runs    []shaping.Output // in visual order, left to right
	advance float64
	text    []rune // the paragraph
	start   int    // the line's first rune in text
	end     int
}

// lines shapes text in size and wraps it to width.
func (d *Doc) lines(text string, size, width float64) []line {
	var out []line
	for _, paragraph := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		runes := []rune(strings.ReplaceAll(paragraph, "\r", " "))
		if len(runes) == 0 {
			out = append(out, line{})
			continue
		}
		// each paragraph takes the direction of its first strong
		// character, left to right without one (dir="auto"): an ID or a
		// Latin sentence in an Arabic page keeps its order
		dir := firstStrong(runes)
		input := shaping.Input{
			Text: runes, RunStart: 0, RunEnd: len(runes), Direction: dir,
			Size: fixed.Int26_6(size * 64), Language: d.lang,
		}
		var shaped []shaping.Output
		for _, run := range d.segmenter.Split(input, d.fonts) {
			shaped = append(shaped, d.shaper.Shape(run))
		}
		levels := d.levels(runes, dir)
		wrapped, _ := d.wrapper.WrapParagraphF(shaping.WrapConfig{Direction: dir}, fixed.Int26_6(width*64), runes, shaping.NewSliceIterator(shaped))
		for _, l := range wrapped {
			runs := visualOrder(l, levels)
			var advance fixed.Int26_6
			for _, r := range runs {
				advance += r.Advance
			}
			start, end := len(runes), 0
			for _, r := range runs {
				start, end = min(start, r.Runes.Offset), max(end, r.Runes.Offset+r.Runes.Count)
			}
			out = append(out, line{runs: runs, advance: float64(advance) / 64, text: runes, start: start, end: end})
		}
	}
	return out
}

// firstStrong is the direction of a paragraph by its first strong
// character outside isolates (Unicode bidi rules P2 and P3), left to right
// when it has none.
func firstStrong(runes []rune) di.Direction {
	isolates := 0
	for _, r := range runes {
		switch r {
		case '\u2066', '\u2067', '\u2068': // LRI, RLI, FSI
			isolates++
			continue
		case '\u2069': // PDI
			if isolates > 0 {
				isolates--
			}
			continue
		}
		if isolates > 0 {
			continue
		}
		props, _ := xbidi.LookupRune(r)
		switch props.Class() {
		case xbidi.L:
			return di.DirectionLTR
		case xbidi.R, xbidi.AL:
			return di.DirectionRTL
		}
	}
	return di.DirectionLTR
}

// levels are the bidi embedding levels of the runes of a paragraph in
// direction dir.
func (d *Doc) levels(runes []rune, dir di.Direction) []bidi.Level {
	def := bidi.LeftToRight
	if dir == di.DirectionRTL {
		def = bidi.RightToLeft
	}
	out := make([]bidi.Level, len(runes))
	segments := d.bidi.Segment(runes, def)
	for i := 0; i < segments.NumRuns(); i++ {
		run := segments.Run(i)
		for j := run.Start; j < run.End && j < len(out); j++ {
			out[j] = run.Level
		}
	}
	return out
}

// visualOrder puts the runs of a line from left to right by the Unicode
// bidi rule L2: from the highest level down to the lowest odd one, every
// stretch of runs at that level or higher is reversed. (The line wrapper's
// own order keeps a number between two right-to-left words in place,
// which breaks Arabic in a left-to-right document.)
func visualOrder(logical shaping.Line, levels []bidi.Level) []shaping.Output {
	runs := append([]shaping.Output(nil), logical...)
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].Runes.Offset < runs[j].Runes.Offset })
	level := make([]bidi.Level, len(runs))
	highest, lowestOdd := bidi.Level(0), bidi.Level(127)
	for i, r := range runs {
		if r.Runes.Offset < len(levels) {
			level[i] = levels[r.Runes.Offset]
		}
		highest = max(highest, level[i])
		if level[i]%2 == 1 {
			lowestOdd = min(lowestOdd, level[i])
		}
	}
	for l := highest; l >= lowestOdd && l > 0; l-- {
		for i := 0; i < len(runs); {
			if level[i] < l {
				i++
				continue
			}
			j := i
			for j < len(runs) && level[j] >= l {
				j++
			}
			for a, b := i, j-1; a < b; a, b = a+1, b-1 {
				runs[a], runs[b] = runs[b], runs[a]
				level[a], level[b] = level[b], level[a]
			}
			i = j
		}
	}
	return runs
}

// leading is the distance of two lines of text in size.
func leading(size float64) float64 { return size * 1.4 }

// room starts a new page when the free space is lower than height.
func (d *Doc) room(height float64) {
	if d.y-height < d.margin && d.y < d.height-d.margin {
		d.newPage()
	}
}

// Paragraph writes text in size and gray over the page's width, with gap
// points of space after it.
func (d *Doc) Paragraph(text string, size, gray, gap float64) {
	for _, l := range d.lines(text, size, d.TextWidth()) {
		d.room(leading(size))
		d.drawLine(l, d.margin, d.TextWidth(), d.y, size, gray)
		d.y -= leading(size)
	}
	d.y -= gap
}

// Row writes label in a column of labelWidth points and value next to it,
// the value wrapped in the rest of the width: on the left and on the
// right in a right-to-left document. A row is never split over pages
// unless it is longer than a page.
func (d *Doc) Row(label, value string, labelWidth, size float64) {
	valueWidth := d.TextWidth() - labelWidth - 12
	labels := d.lines(label, size, labelWidth)
	values := d.lines(value, size, valueWidth)
	n := max(len(labels), len(values))
	if float64(n)*leading(size) < d.height-2*d.margin {
		d.room(float64(n) * leading(size))
	}
	labelX, valueX := d.margin, d.margin+labelWidth+12
	if d.opts.RTL {
		labelX, valueX = d.width-d.margin-labelWidth, d.margin
	}
	for i := 0; i < n; i++ {
		d.room(leading(size))
		if i < len(labels) {
			d.drawLine(labels[i], labelX, labelWidth, d.y, size, Gray)
		}
		if i < len(values) {
			d.drawLine(values[i], valueX, valueWidth, d.y, size, Black)
		}
		d.y -= leading(size)
	}
}

// Rule draws a thin line over the page's width with gap points above and
// below.
func (d *Doc) Rule(gap float64) {
	d.room(2 * gap)
	d.y -= gap
	fmt.Fprintf(d.pages[len(d.pages)-1], "0.8 G 0.5 w %.2f %.2f m %.2f %.2f l S\n", d.margin, d.y, d.width-d.margin, d.y)
	d.y -= gap
}

// drawLine draws l in a column from x, width wide, with its top at top:
// at the column's left, or its right in a right-to-left document.
func (d *Doc) drawLine(l line, x, width, top, size, gray float64) {
	if len(l.runs) == 0 {
		return
	}
	if d.opts.RTL {
		x += width - l.advance
	}
	baseline := top - size*1.07
	page := d.pages[len(d.pages)-1]
	// the line's text in reading order, for search and copy
	fmt.Fprintf(page, "/Span << /ActualText %s >> BDC\n", textString(string(l.text[l.start:min(l.end, len(l.text))])))
	fmt.Fprintf(page, "BT %.2f g\n", gray)
	pen := x
	current := -1
	for _, run := range l.runs {
		f := d.fonts.index(run.Face)
		if f != current {
			fmt.Fprintf(page, "/F%d %.2f Tf\n", f, size)
			current = f
		}
		cluster := -1
		for _, g := range run.Glyphs {
			gid := uint16(g.GlyphID)
			d.used[f][gid] = true
			// the first glyph of a cluster stands for its text
			if g.ClusterIndex != cluster && g.RuneCount > 0 && g.ClusterIndex+g.RuneCount <= len(l.text) {
				if _, known := d.toUnicode[f][gid]; !known {
					d.toUnicode[f][gid] = string(l.text[g.ClusterIndex : g.ClusterIndex+g.RuneCount])
				}
			}
			cluster = g.ClusterIndex
			gx := pen + float64(g.XOffset)/64
			gy := baseline + float64(g.YOffset)/64
			fmt.Fprintf(page, "1 0 0 1 %.2f %.2f Tm <%04X> Tj\n", gx, gy, gid)
			pen += float64(g.XAdvance) / 64
		}
	}
	page.WriteString("ET EMC\n")
}

// Bytes writes the document.
func (d *Doc) Bytes() ([]byte, error) {
	var objects [][]byte
	add := func(body []byte) int {
		objects = append(objects, body)
		return len(objects)
	}
	reserve := func() int { return add(nil) }
	stream := func(dict string, data []byte) []byte {
		var packed bytes.Buffer
		zw, _ := zlib.NewWriterLevel(&packed, zlib.BestCompression)
		zw.Write(data)
		zw.Close()
		return []byte(fmt.Sprintf("<< %s /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", dict, packed.Len(), packed.Bytes()))
	}

	catalog := reserve()
	pagesObj := reserve()
	var fontRefs []string
	for i, t := range d.fonts {
		if len(d.used[i]) == 0 {
			continue
		}
		sub, err := subsetTTF(t.data, d.used[i])
		if err != nil {
			return nil, fmt.Errorf("font %s: %w", t.name, err)
		}
		file := add(stream(fmt.Sprintf("/Length1 %d", len(sub)), sub))
		scale := 1000 / t.upem
		bbox := headBBox(t.data, scale)
		ascent, descent := hheaMetrics(t.data, scale)
		name := subsetTag(t.name, d.used[i]) + "+" + t.name
		descriptor := add([]byte(fmt.Sprintf("<< /Type /FontDescriptor /FontName /%s /Flags 4 /FontBBox [%s] /ItalicAngle 0 /Ascent %.0f /Descent %.0f /CapHeight %.0f /StemV 80 /FontFile2 %d 0 R >>",
			name, bbox, ascent, descent, ascent, file)))
		var widths strings.Builder
		for _, gid := range slices.Sorted(maps.Keys(d.used[i])) {
			fmt.Fprintf(&widths, "%d [%.0f] ", gid, float64(t.face.HorizontalAdvance(font.GID(gid)))*scale)
		}
		cid := add([]byte(fmt.Sprintf("<< /Type /Font /Subtype /CIDFontType2 /BaseFont /%s /CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> /FontDescriptor %d 0 R /CIDToGIDMap /Identity /DW 0 /W [%s] >>",
			name, descriptor, widths.String())))
		cmap := add(stream("", toUnicodeCMap(d.toUnicode[i])))
		font := add([]byte(fmt.Sprintf("<< /Type /Font /Subtype /Type0 /BaseFont /%s /Encoding /Identity-H /DescendantFonts [%d 0 R] /ToUnicode %d 0 R >>", name, cid, cmap)))
		fontRefs = append(fontRefs, fmt.Sprintf("/F%d %d 0 R", i, font))
	}
	resources := fmt.Sprintf("<< /Font << %s >> >>", strings.Join(fontRefs, " "))
	var kids []string
	for _, page := range d.pages {
		content := add(stream("", page.Bytes()))
		obj := add([]byte(fmt.Sprintf("<< /Type /Page /Parent %d 0 R /MediaBox [0 0 %.2f %.2f] /Resources %s /Contents %d 0 R >>", pagesObj, d.width, d.height, resources, content)))
		kids = append(kids, fmt.Sprintf("%d 0 R", obj))
	}
	objects[pagesObj-1] = []byte(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(kids)))
	objects[catalog-1] = []byte(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R /Lang %s /ViewerPreferences << /DisplayDocTitle true >> >>", pagesObj, textString(d.opts.Language)))
	info := add([]byte(fmt.Sprintf("<< /Title %s /Producer (NeoDesk) >>", textString(d.opts.Title))))

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	offsets := make([]int, len(objects))
	for i, body := range objects {
		offsets[i] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n", i+1)
		buf.Write(body)
		buf.WriteString("\nendobj\n")
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root %d 0 R /Info %d 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, catalog, info, xref)
	return buf.Bytes(), nil
}

// headBBox is the font's box from its head table, in thousandths of
// the size.
func headBBox(data []byte, scale float64) string {
	tables, err := tableDirectory(data)
	head := tables["head"]
	if err != nil || len(head) < 44 {
		return "0 -300 1000 1000"
	}
	v := func(at int) float64 { return float64(int16(binary.BigEndian.Uint16(head[at:]))) * scale }
	return fmt.Sprintf("%.0f %.0f %.0f %.0f", v(36), v(38), v(40), v(42))
}

// hheaMetrics are the font's ascender and descender, in thousandths of
// the size.
func hheaMetrics(data []byte, scale float64) (ascent, descent float64) {
	tables, err := tableDirectory(data)
	hhea := tables["hhea"]
	if err != nil || len(hhea) < 8 {
		return 1000, -300
	}
	return float64(int16(binary.BigEndian.Uint16(hhea[4:]))) * scale, float64(int16(binary.BigEndian.Uint16(hhea[6:]))) * scale
}

// textString is s as a PDF text string: UTF-16BE with its byte order
// mark, in hex.
func textString(s string) string {
	var b strings.Builder
	b.WriteString("<FEFF")
	for _, u := range utf16.Encode([]rune(s)) {
		fmt.Fprintf(&b, "%04X", u)
	}
	b.WriteString(">")
	return b.String()
}

// toUnicodeCMap maps glyph ids back to the text they show, so text can be
// searched and copied.
func toUnicodeCMap(m map[uint16]string) []byte {
	gids := slices.Sorted(maps.Keys(m))
	var b strings.Builder
	b.WriteString("/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def\n/CMapName /Adobe-Identity-UCS def\n/CMapType 2 def\n1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n")
	for start := 0; start < len(gids); start += 100 {
		end := min(start+100, len(gids))
		fmt.Fprintf(&b, "%d beginbfchar\n", end-start)
		for _, gid := range gids[start:end] {
			fmt.Fprintf(&b, "<%04X> <", gid)
			for _, u := range utf16.Encode([]rune(m[gid])) {
				fmt.Fprintf(&b, "%04X", u)
			}
			b.WriteString(">\n")
		}
		b.WriteString("endbfchar\n")
	}
	b.WriteString("endcmap\nCMapName currentdict /CMap defineresource pop\nend\nend\n")
	return []byte(b.String())
}

// subsetTag is the six capital letters a subset font's name starts with,
// from the glyphs it holds.
func subsetTag(name string, gids map[uint16]bool) string {
	sum := fnv.New32a()
	sum.Write([]byte(name))
	for _, gid := range slices.Sorted(maps.Keys(gids)) {
		sum.Write([]byte{byte(gid >> 8), byte(gid)})
	}
	h := sum.Sum32()
	tag := make([]byte, 6)
	for i := range tag {
		tag[i] = 'A' + byte(h%26)
		h /= 26
	}
	return string(tag)
}
