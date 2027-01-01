package pdfdoc

import (
	"bytes"
	"compress/gzip"
	"embed"
	"fmt"
	"io"
	"sync"

	"github.com/go-text/typesetting/font"
)

// The fonts every document draws with, in the order a character looks for
// one that has it. Noto Sans covers Latin (Vietnamese too), Greek and
// Cyrillic; Noto Sans Arabic, Devanagari and Thai their scripts; Droid
// Sans Fallback Chinese and Japanese (one file of about 4 MB in place of
// Noto CJK fonts of 5 to 10 MB per language), Nanum Gothic the Korean
// syllables Droid lacks. They are kept gzipped (3.3 MB together).
// Licences: fonts/Noto-OFL.txt and fonts/NanumGothic-OFL.txt (SIL Open
// Font License 1.1), fonts/DroidSansFallback-Apache-2.0.txt (Apache
// License 2.0); all allow embedding a font in a document and handing it
// on.
//
//go:embed fonts/*.ttf.gz
var fontFiles embed.FS

var fontNames = []string{
	"NotoSans-Regular",
	"NotoSansArabic-Regular",
	"NotoSansDevanagari-Regular",
	"NotoSansThai-Regular",
	"DroidSansFallbackFull",
	"NanumGothic-Regular",
}

// typeface is one embedded font: its file and the parsed face.
type typeface struct {
	name string
	data []byte
	face *font.Face
	upem float64
}

var loadFonts = sync.OnceValues(func() ([]*typeface, error) {
	out := make([]*typeface, 0, len(fontNames))
	for _, name := range fontNames {
		packed, err := fontFiles.ReadFile("fonts/" + name + ".ttf.gz")
		if err != nil {
			return nil, err
		}
		zr, err := gzip.NewReader(bytes.NewReader(packed))
		if err != nil {
			return nil, fmt.Errorf("font %s: %w", name, err)
		}
		data, err := io.ReadAll(zr)
		if err != nil {
			return nil, fmt.Errorf("font %s: %w", name, err)
		}
		face, err := font.ParseTTF(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("font %s: %w", name, err)
		}
		out = append(out, &typeface{name: name, data: data, face: face, upem: float64(face.Upem())})
	}
	return out, nil
})

// fontmap picks the first font that has a character, the first font for a
// character none has (it draws the font's empty box).
type fontmap []*typeface

func (m fontmap) ResolveFace(r rune) *font.Face {
	for _, t := range m {
		if _, ok := t.face.NominalGlyph(r); ok {
			return t.face
		}
	}
	return m[0].face
}

// index is the position of face in the map.
func (m fontmap) index(face *font.Face) int {
	for i, t := range m {
		if t.face == face {
			return i
		}
	}
	return 0
}
