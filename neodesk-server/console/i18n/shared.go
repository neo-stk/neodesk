package i18n

import (
	"crypto/sha256"
	"errors"
	"runtime"
	"strings"
	"sync"
	"weak"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// parsedFile is the content of one language file after parsing. Bundles
// that load files with the same bytes share it: a bundle only reads its
// texts after the load, and one process can hold many bundles (the tests
// of a package start a console per test, each with every language).
type parsedFile struct {
	// data is what the file holds, without unsafe keys; nil for a file
	// that holds null.
	data any
}

type contentKey [sha256.Size]byte

// parsedFiles finds the parsed content of a file by its bytes. An entry
// lasts as long as a bundle holds its content.
var parsedFiles = struct {
	sync.Mutex
	byContent map[contentKey]weak.Pointer[parsedFile]
}{byContent: map[contentKey]weak.Pointer[parsedFile]{}}

// parseFile parses the bytes of a language file, or returns the content a
// bundle already holds for the same bytes.
func parseFile(raw []byte) (*parsedFile, error) {
	key := contentKey(sha256.Sum256(raw))
	parsedFiles.Lock()
	held := parsedFiles.byContent[key].Value()
	parsedFiles.Unlock()
	if held != nil {
		return held, nil
	}
	data, err := parseJSON(strings.TrimPrefix(httpx.DecodeUTF8(raw), byteOrderMark))
	if err != nil {
		return nil, err
	}
	parsed := &parsedFile{data: data}
	if data == nil {
		return parsed, nil
	}
	if _, isObject := data.(*Object); !isObject {
		return nil, errors.New("the file holds no texts")
	}
	parsed.data = withoutUnsafeKeys(data)

	parsedFiles.Lock()
	defer parsedFiles.Unlock()
	if held := parsedFiles.byContent[key].Value(); held != nil {
		return held, nil
	}
	entry := weak.Make(parsed)
	parsedFiles.byContent[key] = entry
	runtime.AddCleanup(parsed, func(key contentKey) {
		parsedFiles.Lock()
		defer parsedFiles.Unlock()
		if parsedFiles.byContent[key] == entry {
			delete(parsedFiles.byContent, key)
		}
	}, key)
	return parsed, nil
}
