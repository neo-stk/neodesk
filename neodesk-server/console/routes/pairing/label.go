package pairing

import (
	"unicode/utf16"

	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
)

// maxLabel is the length of a label in UTF-16 units, which is how the
// console has always counted characters.
const maxLabel = 64

// labelOf reads the label from the request body: whatever was sent, as
// the text JavaScript's String() makes of it, without the white space
// around it, cut to 64 units. Half a character at the cut becomes U+FFFD.
// Nothing, null, false, 0 and "" are no label.
func labelOf(v middleware.Value) string {
	if !v.Truthy() {
		return ""
	}
	units := utf16.Encode([]rune(jsbind.Trim(jsbind.Of(v).ToString())))
	return string(utf16.Decode(units[:min(len(units), maxLabel)]))
}
