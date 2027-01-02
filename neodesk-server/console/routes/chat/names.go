package chat

import (
	"unicode/utf16"

	"github.com/neodeskapp/neodesk/neodesk-server/console/webui"
)

// storedExtension is the extension a file is stored with: the first ten
// characters of the uploaded name's extension, counted the way JavaScript
// counts them (a character outside the basic plane is two).
func storedExtension(original string) string {
	units := utf16.Encode([]rune(webui.Extname(original)))
	if len(units) > 10 {
		units = units[:10]
	}
	return string(utf16.Decode(units))
}
