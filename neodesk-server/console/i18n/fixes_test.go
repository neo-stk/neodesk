package i18n

import (
	"encoding/base64"
	"math"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// The bug fixes of BUGS.md that change answers the Node recordings in
// testdata hold. Each fix rewrites the recorded vectors it changes into
// what the console answers now, before the replays compare them;
// TestEveryFixChangesItsVectors fails for a fix that changes none.

// vectorFix is one bug fix's rewrite of one file of vectors. rewrite
// changes the parsed file and returns how many vectors it changed.
type vectorFix struct {
	bug, file string
	rewrite   func(t testing.TB, file any) int
}

var vectorFixes = []vectorFix{
	// The names every JavaScript object has are no languages.
	{"L1", "edge.json", inheritedNamesNotInSnapshot},
	{"L1", "routes-edge.json", inheritedNamesNotValidated},
	{"L1", "routes-upload.json", inheritedNamesNotValidated},
	{"L1", "pick.json", pickWith(pickRules{loadedOnly: true})},

	// A query or cookie value that is not a string counts as not given.
	{"L2", "pick.json", pickWith(pickRules{loadedOnly: true, textOnly: true})},

	// A value that is no language gives way to the next source.
	{"L4", "pick.json", pickWith(pickRules{loadedOnly: true, textOnly: true, skipUnknown: true})},

	// A browser tag that names no console language finds the one it
	// means: zh-Hant, zh-HK and zh-MO Traditional Chinese, no and nn
	// Norwegian Bokmål, ZH-TW and DE the files' spelling.
	{"i18n sweep", "pick.json", pickWith(pickRules{loadedOnly: true, textOnly: true, skipUnknown: true, regional: true})},

	// A file that holds null is not loaded.
	{"L5", "edge.json", nullFileNotInSnapshot},
	{"L5", "defaults.json", nullFileNotInDefaultSnapshots},
	{"L5", "routes-edge.json", nullFileNoLanguage},

	// An upload of a code outside the language table is refused.
	{"L7", "upload.json", uploadsRefused(400, "Invalid language code",
		// written but never loaded
		"new code not in the table", "five letter name", "region code name", "json in the middle",
		// a string Save refused with 500
		"upper case name", "name with percent escapes", "name with nul", "meta code with traversal", "meta code dotdot",
		"meta code with slash", "meta code proto", "meta code astral", "code base64", "production: bad code format")},

	// What the form parser refuses is 413 or 400 with its message, also
	// in production.
	{"L8", "upload.json", parserRefusalsAre4xx},

	// A code that is not a string is refused like any code outside the
	// table, whatever its length.
	{"L10", "upload.json", uploadsRefused(400, "Invalid language code",
		"meta code number", "meta code array of two", "meta code true", "meta code object",
		"code twice", "code object", "code index three", "code then code object", "code object then code")},

	// A field or filename* in another charset is decoded instead of
	// dropped: these upload as the same form in UTF-8 or Latin-1 does.
	{"L11", "upload.json", uploadsAnswerAs(map[string]string{
		"extended file name other charset": "extended file name",
		"code with other charset":          "code latin1",
	})},

	// A file that holds no object is no language: Node saved it in place of
	// the language, and answered 500 for null.
	{"upload of a value", "upload.json", uploadedValuesRefused},

	// The translations page reads a file with a byte order mark as it
	// reads the same file without one.
	{"L12", "panel-edge.json", markedFileRead},

	// A file that holds null and a broken reference file get a row with
	// their error instead of a 500 for the whole page.
	{"L13", "panel-edge.json", brokenFilesListed},

	// The missing keys of a code that is not a language code are refused.
	{"L14", "panel-edge.json", missingRefusesBadCodes},

	// Deleting a language that has no file and is not loaded is 404.
	{"L18", "routes-edge.json", deleteWithoutFileNotFound},
	{"L18", "routes-upload.json", deleteWithoutFileNotFound},

	// The keys __proto__, prototype and constructor are dropped at every
	// level when a file is loaded and before one is saved.
	{"L19", "edge.json", unsafeKeysDroppedInSnapshot("en")},
	{"L19", "defaults.json", unsafeKeysDroppedForEveryDefault},
	{"L19", "routes-edge.json", unsafeKeysDroppedInRoutes},
	{"L19", "upload.json", unsafeKeysDroppedInUploads},

	// Only a string is a translation: anything else falls back to the
	// default language's text, then to the key.
	{"L21", "edge.json", textOnlyTranslations("testdata/lang-edge", "en")},
	{"L21", "defaults.json", textOnlyTranslationsForEveryDefault},

	// The translations page counts a text the same as English as not
	// translated, unless the language writes it the same: the overview
	// gives the count and a coverage without them, the missing keys list
	// them. Each answer is the Node console's, with that counting added.
	{"#390", "panel-edge.json", englishCopiesCounted},

	// The translations page's list says a language is written right to
	// left as the console does: from the file's "direction" or "rtl", and
	// without them from the language table.
	{"list direction", "panel-edge.json", listDirectionLikeTheConsole},

	// The list names a language's coverage coverage_percent, as the
	// formats standard names a percent. The fixes above compute the
	// console's answers with Node's name; this one comes last.
	{"#793", "panel-edge.json", coveragePercentNamed},

	// The validation report sends the coverage as coverage_percent, a
	// number rounded to one decimal, null where there is nothing to
	// count, instead of Node's text ("98.7", "NaN"). Last, after the
	// fixes that compute reports with Node's text.
	{"#822", "edge.json", coveragePercentInSnapshots},
	{"#822", "defaults.json", coveragePercentForEveryDefault},
	{"#822", "routes-edge.json", coveragePercentInRoutes},
	{"#822", "routes-upload.json", coveragePercentInRoutes},

	// A file that holds a text, a number or a list is not loaded, like one
	// that holds null. Last, because it takes over the null file's answers
	// as the fixes above leave them.
	{"file of a value", "edge.json", valueFilesNotLoaded},
	{"file of a value", "defaults.json", valueFilesNotLoadedForEveryDefault},
	{"file of a value", "routes-edge.json", valueFilesNoLanguages},
}

// fixedVectors reads a file of vectors with every fix applied.
func fixedVectors(t testing.TB, name string) any {
	t.Helper()
	v := vectors(t, name)
	for _, f := range vectorFixes {
		if f.file == name {
			f.rewrite(t, v)
		}
	}
	return v
}

func TestEveryFixChangesItsVectors(t *testing.T) {
	files := map[string]any{}
	for _, f := range vectorFixes {
		v, ok := files[f.file]
		if !ok {
			v = vectors(t, f.file)
			files[f.file] = v
		}
		n := f.rewrite(t, v)
		if n == 0 {
			t.Errorf("%s changes no vector of %s", f.bug, f.file)
			continue
		}
		t.Logf("%s changes %d vectors of %s", f.bug, n, f.file)
	}
}

// nodeInheritedNames are the names every JavaScript object answers to,
// which Node took for languages.
var nodeInheritedNames = map[string]bool{
	"constructor": true, "__defineGetter__": true, "__defineSetter__": true, "hasOwnProperty": true,
	"__lookupGetter__": true, "__lookupSetter__": true, "isPrototypeOf": true, "propertyIsEnumerable": true,
	"toString": true, "valueOf": true, "__proto__": true, "toLocaleString": true,
}

const notFoundReport = `{"valid":false,"error":"Language not found"}`

// setIf sets key of the vector to value when it differs and reports
// whether it did.
func setIf(v any, key string, value any) bool {
	o := v.(*Object)
	if old, ok := o.Get(key); ok && stringify(old, "") == stringify(value, "") {
		return false
	}
	o.Set(key, value)
	return true
}

// setAll applies setIf to key, value pairs and reports whether any changed.
func setAll(v any, pairs ...any) bool {
	changed := false
	for i := 0; i+1 < len(pairs); i += 2 {
		if setIf(v, pairs[i].(string), pairs[i+1]) {
			changed = true
		}
	}
	return changed
}

// answerJSON sets a route vector's answer to a small JSON body without
// compression.
func answerJSON(v any, status int, body string) bool {
	return setAll(v, "status", float64(status), "body", body, "etag", httpx.ETag([]byte(body)),
		"contentType", "application/json; charset=utf-8", "contentEncoding", nil, "vary", nil)
}

// --- L1 ---

func inheritedNamesNotInSnapshot(t testing.TB, file any) int {
	n := 0
	snapshot := at(file, "snapshot").(*Object)
	for _, code := range snapshot.Keys() {
		if nodeInheritedNames[code] && setAll(at(snapshot, code), "has", false, "validate", notFoundReport) {
			n++
		}
	}
	return n
}

func inheritedNamesNotValidated(t testing.TB, file any) int {
	n := 0
	for _, c := range list(file, "vectors") {
		code, isValidate := strings.CutPrefix(str(c, "path"), "/api/i18n/validate/")
		if str(c, "method") == "GET" && isValidate && nodeInheritedNames[code] &&
			answerJSON(c, 200, `{"success":true,"data":`+notFoundReport+`}`) {
			n++
		}
	}
	return n
}

// --- L5 ---

// edgeNullLanguage is the language whose file in testdata/lang-edge holds
// null.
const edgeNullLanguage = "fr"

func nullFileNotInSnapshot(t testing.TB, file any) int {
	if entry, ok := at(file, "snapshot", edgeNullLanguage).(*Object); ok && setIf(entry, "has", false) {
		return 1
	}
	return 0
}

func nullFileNotInDefaultSnapshots(t testing.TB, file any) int {
	n := 0
	for _, def := range file.(*Object).Keys() {
		n += nullFileNotInSnapshot(t, at(file, def))
	}
	return n
}

func nullFileNoLanguage(t testing.TB, file any) int {
	return noLanguageInRoutes(file, edgeNullLanguage)
}

func noLanguageInRoutes(file any, code string) int {
	n := 0
	for _, c := range list(file, "vectors") {
		if slices.Contains(strs(c, "removeFiles"), code+".json") {
			continue
		}
		switch method, path := str(c, "method"), str(c, "path"); {
		case method == "GET" && path == "/api/i18n/validate/"+code:
			if answerJSON(c, 200, `{"success":true,"data":`+notFoundReport+`}`) {
				n++
			}
		case method == "GET" && path == "/api/i18n/translations/"+code:
			if answerJSON(c, 404, `{"success":false,"error":"Language not found"}`) {
				n++
			}
		case method == "POST" && path == "/api/i18n/set/"+code:
			changed := answerJSON(c, 400, `{"success":false,"error":"Language not supported"}`)
			if setAll(c, "setCookie", []any{}, "persisted", []any{}, "sessionPreferred", nil) || changed {
				n++
			}
		}
	}
	return n
}

// --- files that hold a value ---

// edgeValueLanguages are the languages whose files in testdata/lang-edge
// hold a list, a text and a number.
var edgeValueLanguages = []string{"es", "it", "pt"}

// withoutValueLanguages is a map or a list of languages without them.
func withoutValueLanguages(v any) any {
	if o, ok := v.(*Object); ok {
		out := NewObject()
		for _, code := range o.Keys() {
			if !slices.Contains(edgeValueLanguages, code) {
				out.Set(code, at(o, code))
			}
		}
		return out
	}
	return slices.DeleteFunc(slices.Clone(v.([]any)), func(e any) bool {
		return slices.Contains(edgeValueLanguages, str(e, "code"))
	})
}

func parsedVector(t testing.TB, text string) any {
	t.Helper()
	v, err := parseJSON(text)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// valueFilesNotLoaded gives these languages the answers of the language
// whose file holds null.
func valueFilesNotLoaded(t testing.TB, file any) int {
	n := 0
	logs := []any{}
	for _, line := range strs(file, "logs") {
		logs = append(logs, strings.Replace(line, "Loaded languages 12", "Loaded languages 9", 1))
		if strings.HasPrefix(line, "Failed to load language "+edgeNullLanguage) {
			for _, code := range edgeValueLanguages {
				logs = append(logs, "Failed to load language "+code+" the file holds no texts")
			}
		}
	}
	if setIf(file, "logs", logs) {
		n++
	}
	for _, key := range []string{"available", "list"} {
		if setIf(file, key, stringify(withoutValueLanguages(parsedVector(t, str(file, key))), "")) {
			n++
		}
	}
	b, _ := loaded(t, copyDir(t, "testdata/lang-edge"), "en")
	sets := varSets(t)
	for _, c := range list(file, "translate") {
		if slices.Contains(edgeValueLanguages, str(c, "lang")) && !flag(c, "builtin") &&
			setIf(c, "result", obj("type", "string", "value", defaultText(b, "en", c, sets))) {
			n++
		}
	}
	return n + valueFilesNotInSnapshot(file)
}

func valueFilesNotInSnapshot(file any) int {
	n := 0
	for _, code := range edgeValueLanguages {
		if setIf(at(file, "snapshot"), code, at(file, "snapshot", edgeNullLanguage)) {
			n++
		}
	}
	return n
}

func valueFilesNotLoadedForEveryDefault(t testing.TB, file any) int {
	n := 0
	for _, def := range file.(*Object).Keys() {
		if !slices.Contains(edgeValueLanguages, def) {
			n += valueFilesNotInSnapshot(at(file, def))
		}
	}
	for _, def := range edgeValueLanguages {
		if _, recorded := file.(*Object).Get(def); recorded && setIf(file, def, at(file, edgeNullLanguage)) {
			n++
		}
	}
	return n
}

func valueFilesNoLanguages(t testing.TB, file any) int {
	n := 0
	for _, code := range edgeValueLanguages {
		n += noLanguageInRoutes(file, code)
	}
	etags := map[string]string{}
	for _, c := range list(file, "vectors") {
		if str(c, "path") != "/api/i18n/languages" {
			continue
		}
		old := str(c, "etag")
		if str(c, "method") == "GET" {
			answer := parsedVector(t, str(c, "body"))
			setAll(answer, "data", withoutValueLanguages(at(answer, "data")), "list", withoutValueLanguages(at(answer, "list")))
			body := stringify(answer, "")
			etags[old] = httpx.ETag([]byte(body))
			setIf(c, "body", body)
		}
		if etag, ok := etags[old]; ok && setIf(c, "etag", etag) {
			n++
		}
	}
	return n
}

// --- L18 ---

func deleteWithoutFileNotFound(t testing.TB, file any) int {
	n := 0
	for _, c := range list(file, "vectors") {
		code, isDelete := strings.CutPrefix(str(c, "path"), "/api/i18n/")
		if str(c, "method") != "DELETE" || !isDelete || !ValidCode(code) || code == "en" || code == "pl" {
			continue
		}
		if _, err := os.Stat(filepath.Join("testdata", str(file, "label"), code+".json")); !os.IsNotExist(err) {
			continue
		}
		changed := answerJSON(c, 404, `{"success":false,"error":"Language not found"}`)
		if setAll(c, "audit", []any{}, "removed", []any{}) || changed {
			n++
		}
	}
	return n
}

// --- L19 ---

// dropUnsafe is v without the keys __proto__, prototype and constructor
// at any level.
func dropUnsafe(v any) any {
	switch x := v.(type) {
	case *Object:
		out := NewObject()
		for _, k := range x.Keys() {
			if k != "__proto__" && k != "prototype" && k != "constructor" {
				inner, _ := x.Get(k)
				out.Set(k, dropUnsafe(inner))
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, inner := range x {
			out[i] = dropUnsafe(inner)
		}
		return out
	}
	return v
}

// dropUnsafeText is dropUnsafe on JSON text.
func dropUnsafeText(t testing.TB, text string, indent string) string {
	t.Helper()
	return stringify(dropUnsafe(mustParse(t, text)), indent)
}

// unsafePath reports whether a dot path has a segment dropUnsafe drops.
func unsafePath(path string) bool {
	return slices.ContainsFunc(strings.Split(path, "."), UnsafeKey)
}

// dropUnsafeInDescribed rewrites a value the vector script described.
func dropUnsafeInDescribed(t testing.TB, described any) bool {
	if kind := str(described, "type"); kind != "object" && kind != "array" {
		return false
	}
	return setIf(described, "value", dropUnsafeText(t, str(described, "value"), ""))
}

// dropUnsafeInReport rewrites a validation report (JSON text): the paths
// with an unsafe segment leave its lists, and the coverage is counted
// against the default language's keys without them.
func dropUnsafeInReport(t testing.TB, report string, defaultTexts any) string {
	r := mustParse(t, report).(*Object)
	if _, listed := r.Get("missing"); !listed {
		return report
	}
	for _, name := range []string{"missing", "extra"} {
		var kept []any
		for _, p := range list(r, name) {
			if !unsafePath(p.(string)) {
				kept = append(kept, p)
			}
		}
		r.Set(name, append([]any{}, kept...))
	}
	missing := len(list(r, "missing"))
	r.Set("valid", missing == 0)
	if _, counted := r.Get("coverage"); counted {
		total := float64(len(allKeys(dropUnsafe(defaultTexts), "")))
		r.Set("coverage", toFixed1((total-float64(missing))/total*100))
	}
	return stringify(r, "")
}

// unsafeKeysDroppedInSnapshot rewrites a snapshot and its translate
// vectors; def is the default language the vectors were made with.
func unsafeKeysDroppedInSnapshot(def string) func(t testing.TB, file any) int {
	return func(t testing.TB, file any) int {
		n := 0
		snapshot := at(file, "snapshot").(*Object)
		var defaultTexts any
		switch described := at(snapshot, def, "translations"); str(described, "type") {
		case "object", "array":
			defaultTexts = mustParse(t, str(described, "value"))
		case "string":
			defaultTexts = str(described, "value")
		}
		for _, code := range snapshot.Keys() {
			entry := at(snapshot, code)
			changed := dropUnsafeInDescribed(t, at(entry, "translations"))
			if dropUnsafeInDescribed(t, at(entry, "merged")) {
				changed = true
			}
			if setIf(entry, "validate", dropUnsafeInReport(t, str(entry, "validate"), defaultTexts)) {
				changed = true
			}
			if changed {
				n++
			}
		}
		for _, c := range list(file, "translate") {
			if dropUnsafeInDescribed(t, at(c, "result")) {
				n++
			}
		}
		return n
	}
}

func unsafeKeysDroppedForEveryDefault(t testing.TB, file any) int {
	n := 0
	for _, def := range file.(*Object).Keys() {
		n += unsafeKeysDroppedInSnapshot(def)(t, at(file, def))
	}
	return n
}

func unsafeKeysDroppedInRoutes(t testing.TB, file any) int {
	n := 0
	etags := map[string]string{}
	for _, c := range list(file, "vectors") {
		if str(c, "method") != "GET" || num(c, "status") != 200 {
			continue
		}
		answer := mustParse(t, str(c, "body"))
		data := at(answer, "data")
		switch path := str(c, "path"); {
		case strings.HasPrefix(path, "/api/i18n/translations/"):
			answer.(*Object).Set("data", dropUnsafe(data))
		case strings.HasPrefix(path, "/api/i18n/validate/"):
			var defaultTexts any
			if raw, err := os.ReadFile(filepath.Join("testdata", str(file, "label"), "en.json")); err == nil && !slices.Contains(strs(c, "removeFiles"), "en.json") {
				defaultTexts = mustParse(t, string(raw))
			}
			answer.(*Object).Set("data", mustParse(t, dropUnsafeInReport(t, stringify(data, ""), defaultTexts)))
		default:
			continue
		}
		body := stringify(answer, "")
		if setAll(c, "body", body, "etag", httpx.ETag([]byte(body))) {
			n++
			if len(strs(c, "removeFiles")) == 0 && len(list(c, "before")) == 0 {
				etags[str(c, "path")] = str(c, "etag")
			}
		}
	}
	// A HEAD answer has the ETag of the GET answer's body
	for _, c := range list(file, "vectors") {
		if etag, ok := etags[str(c, "path")]; ok && str(c, "method") == "HEAD" && len(strs(c, "removeFiles")) == 0 && setIf(c, "etag", etag) {
			n++
		}
	}
	return n
}

func unsafeKeysDroppedInUploads(t testing.TB, file any) int {
	n := 0
	for _, c := range list(file) {
		changed, ok := at(c, "changed").(*Object)
		if !ok {
			continue
		}
		for _, name := range changed.Keys() {
			raw, err := base64.StdEncoding.DecodeString(str(changed, name))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(name, ".json") || !strings.HasPrefix(string(raw), "{") {
				continue
			}
			text := dropUnsafeText(t, string(raw), "  ")
			if setIf(changed, name, base64.StdEncoding.EncodeToString([]byte(text))) {
				n++
			}
		}
	}
	return n
}

// --- L21 ---

// textOnlyTranslations rewrites the translate vectors whose value was not
// a string, made on the files of dir with the default language def.
func textOnlyTranslations(dir, def string) func(t testing.TB, file any) int {
	return func(t testing.TB, file any) int {
		return textOnlyIn(t, list(file, "translate"), dir, def)
	}
}

func textOnlyTranslationsForEveryDefault(t testing.TB, file any) int {
	n := 0
	for _, def := range file.(*Object).Keys() {
		n += textOnlyIn(t, list(at(file, def), "translate"), "testdata/lang-edge", def)
	}
	return n
}

func textOnlyIn(t testing.TB, vectors []any, dir, def string) int {
	b, _ := loaded(t, copyDir(t, dir), def)
	sets := varSets(t)
	n := 0
	for _, c := range vectors {
		kind := str(c, "result", "type")
		if kind == "string" || kind == "function" || kind == "throws" || flag(c, "builtin") {
			continue
		}
		want := str(c, "key")
		if str(c, "lang") != def {
			want = defaultText(b, def, c, sets)
		}
		if setIf(c, "result", obj("type", "string", "value", want)) {
			n++
		}
	}
	return n
}

// defaultText is the answer to a translate vector whose language lacks the
// text: the default language's, else the key.
func defaultText(b *Bundle, def string, c any, sets []Vars) string {
	key := str(c, "key")
	want, isText := lookup(b.translations[def], key).(string)
	if !isText {
		return key
	}
	if idx := int(num(c, "vars")); idx >= 0 {
		// The placeholders in the order of a JavaScript object's keys
		ordered := NewObject()
		for _, v := range sets[idx] {
			ordered.Set(v.Name, v.Value)
		}
		for _, name := range ordered.Keys() {
			v, _ := ordered.Get(name)
			want = strings.ReplaceAll(want, "{"+name+"}", varText(v))
		}
	}
	return want
}

// --- uploads ---

// uploadsRefused rewrites the named vectors of upload.json into a refusal
// that writes nothing.
func uploadsRefused(status int, message string, names ...string) func(t testing.TB, file any) int {
	return func(t testing.TB, file any) int {
		n := 0
		for _, c := range list(file) {
			if !slices.Contains(names, str(c, "name")) {
				continue
			}
			if setAll(c, "status", float64(status), "body", `{"success":false,"error":"`+message+`"}`,
				"changed", NewObject(), "audit", []any{}) {
				n++
			} else {
				t.Errorf("%s: the vector is already refused that way", str(c, "name"))
			}
		}
		if n != len(names) {
			t.Errorf("%d of the %d named vectors found", n, len(names))
		}
		return n
	}
}

// uploadedValuesRefused refuses the uploads of a file that holds no
// object; the language they were for stays out of the list.
func uploadedValuesRefused(t testing.TB, file any) int {
	names := []string{"null", "number", "string", "array", "false"}
	var before any
	for _, c := range list(file) {
		if str(c, "name") == "null" {
			before = at(c, "available")
		}
	}
	for _, c := range list(file) {
		if slices.Contains(names, str(c, "name")) {
			setIf(c, "available", before)
		}
	}
	return uploadsRefused(400, "Invalid JSON file", names...)(t, file)
}

// uploadsAnswerAs rewrites each named vector of upload.json into the
// answer of the vector it maps to.
func uploadsAnswerAs(like map[string]string) func(t testing.TB, file any) int {
	return func(t testing.TB, file any) int {
		byName := map[string]any{}
		for _, c := range list(file) {
			byName[str(c, "name")] = c
		}
		n := 0
		for name, other := range like {
			c, model := byName[name], byName[other]
			if c == nil || model == nil {
				t.Fatalf("no vector %q or %q", name, other)
			}
			var pairs []any
			for _, key := range []string{"status", "body", "contentTypeOut", "changed", "audit", "available"} {
				pairs = append(pairs, key, at(model, key))
			}
			if setAll(c, pairs...) {
				n++
			}
		}
		return n
	}
}

// parserMessages are the refusals of the form parser, with the status
// they get now.
var parserMessages = map[string]int{
	"File too large": 413, "Field value too long": 413,
	"Unexpected file field": 400, "Only JSON files allowed": 400, "Field name missing": 400,
	"Malformed part header": 400, "Unexpected end of form": 400, "Malformed content type": 400,
	"Multipart: Boundary not found": 400,
}

func parserRefusalsAre4xx(t testing.TB, file any) int {
	// In production Node hid the parser's message
	hidden := map[string]string{"production: wrong field": "Unexpected file field", "production: too large": "File too large"}
	n := 0
	for _, c := range list(file) {
		if num(c, "status") != 500 {
			continue
		}
		answer, err := parseJSON(str(c, "body"))
		if err != nil {
			t.Fatalf("%s: %v", str(c, "name"), err)
		}
		message := str(answer, "error")
		if m, ok := hidden[str(c, "name")]; ok {
			message = m
		}
		status, ok := parserMessages[message]
		if strings.HasPrefix(message, "Unsupported content type: ") {
			status, ok = 400, true
		}
		if ok && setAll(c, "status", float64(status), "body", `{"success":false,"error":"`+message+`"}`) {
			n++
		}
	}
	return n
}

// --- the translations page ---

// panelFolder makes the folder of a vector of panel-edge.json: the edge
// fixture with the vector's files removed and written.
func panelFolder(t testing.TB, c any) string {
	t.Helper()
	dir := copyDir(t, "testdata/lang-edge")
	for _, f := range strs(c, "removeFiles") {
		if err := os.RemoveAll(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	if o, ok := at(c, "write").(*Object); ok {
		for _, k := range o.Keys() {
			if err := os.WriteFile(filepath.Join(dir, k), []byte(str(o, k)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

// panelAnswer is the answer to the vector's request on dir, counting the
// texts the same as English as the Node console did (#390 changes that).
func panelAnswer(t testing.TB, dir string, c any) answer {
	t.Helper()
	return panelAnswerCounting(t, dir, c, true)
}

// panelAnswerCounting is the answer to the vector's request on dir, with
// the texts the same as English counted as the Node console did (node) or
// as not translated.
func panelAnswerCounting(t testing.TB, dir string, c any, node bool) answer {
	t.Helper()
	h, _, _ := handlersFor(t, dir, time.Now())
	h.nodeCoverage = node
	h.nodeDirection = true
	h.nodeCoverageName = true
	srv := httptest.NewServer(routes(h))
	defer srv.Close()
	return do(t, srv.URL, str(c, "method"), str(c, "path"), nil, nil, 0)
}

func isOverview(c any) bool {
	return str(c, "method") == "GET" && str(c, "path") == "/api/panel/languages"
}

// answerPanel sets a panel vector's answer.
func answerPanel(c any, status int, body string) bool {
	return setAll(c, "status", float64(status), "body", body, "etag", httpx.ETag([]byte(body)))
}

// withRow is an overview's body with the row of code taken from another
// overview of the same folder.
func withRow(t testing.TB, body, from, code string) string {
	t.Helper()
	rowOf := func(overview any) (int, any) {
		for i, row := range list(overview, "languages") {
			if str(row, "code") == code {
				return i, row
			}
		}
		t.Fatalf("no row of %s in %s", code, short(stringify(overview, "")))
		return 0, nil
	}
	out, source := mustParse(t, body), mustParse(t, from)
	i, _ := rowOf(out)
	_, row := rowOf(source)
	list(out, "languages")[i] = row
	return stringify(out, "")
}

// markedFileRead rewrites what the edge fixture's de.json, which starts
// with a byte order mark, changes: its row in the overview and its
// missing keys are those of the same file without the mark.
func markedFileRead(t testing.TB, file any) int {
	n := 0
	for _, c := range list(file) {
		dir := panelFolder(t, c)
		de := filepath.Join(dir, "de.json")
		raw, err := os.ReadFile(de)
		if err != nil || !strings.HasPrefix(string(raw), byteOrderMark) || len(brokenFiles(t, dir, c)) > 0 {
			continue
		}
		if err := os.WriteFile(de, raw[len(byteOrderMark):], 0o644); err != nil {
			t.Fatal(err)
		}
		plain := panelAnswer(t, dir, c)
		switch {
		case isOverview(c) && num(c, "status") == 200 && plain.status == 200 && strings.Contains(str(c, "body"), `"code":"de"`):
			if answerPanel(c, 200, withRow(t, str(c, "body"), plain.body, "de")) {
				n++
			}
		case str(c, "path") == "/api/panel/languages/de/missing" && num(c, "status") == 500 && plain.status == 200:
			if answerPanel(c, 200, plain.body) {
				n++
			}
		}
	}
	return n
}

// brokenFilesListed rewrites the answers Node failed with 500 because a
// file held null or a reference file (en.json, pl.json) was broken. The
// answers are those for the folder without these files, and the overview
// has a row with the error for each of them.
func brokenFilesListed(t testing.TB, file any) int {
	n := 0
	for _, c := range list(file) {
		if num(c, "status") != 500 {
			continue
		}
		dir := panelFolder(t, c)
		errs := brokenFiles(t, dir, c)
		target, isMissing := strings.CutSuffix(strings.TrimPrefix(str(c, "path"), "/api/panel/languages/"), "/missing")
		if _, broken := errs[target]; len(errs) == 0 || (isMissing && broken) {
			continue
		}
		for code := range errs {
			if err := os.Remove(filepath.Join(dir, code+".json")); err != nil {
				t.Fatal(err)
			}
		}
		without := panelAnswer(t, dir, c)
		if without.status != 200 {
			continue
		}
		body := without.body
		if isOverview(c) {
			body = withErrorRows(t, body, errs)
		}
		if answerPanel(c, 200, body) {
			n++
		}
	}
	return n
}

// brokenFiles are the files of dir that made Node's answer to the vector c
// fail: in the overview a file that holds null, and en.json or pl.json
// when it holds null or does not parse; for the missing keys only the
// latter. They map the language code to the error.
func brokenFiles(t testing.TB, dir string, c any) map[string]string {
	t.Helper()
	errs := map[string]string{}
	items, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		name := item.Name()
		code, isJSON := strings.CutSuffix(name, ".json")
		if !isOverview(c) && code != "en" && code != "pl" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if !isJSON || err != nil {
			continue
		}
		data, err := parseJSON(strings.TrimPrefix(decodeUTF8(raw), byteOrderMark))
		switch {
		case err == nil && data == nil:
			errs[code] = "Cannot convert undefined or null to object"
		case err != nil && (code == "en" || code == "pl"):
			errs[code] = err.Error()
		}
	}
	return errs
}

// withErrorRows adds the rows of broken files to an overview, in file name
// order.
func withErrorRows(t testing.TB, body string, errs map[string]string) string {
	t.Helper()
	overview := mustParse(t, body)
	total := num(overview, "refKeyCount")
	rows := list(overview, "languages")
	if total == 0 {
		return body
	}
	for code, message := range errs {
		rows = append(rows, obj("code", code, "name", code, "native", code, "flag", "", "rtl", false, "needs_review", true,
			"is_reference", code == "en" || code == "pl", "total_keys", 0.0, "missing_keys", total, "extra_keys", 0.0,
			"empty_keys", 0.0, "coverage", 0.0, "error", message))
	}
	slices.SortStableFunc(rows, func(a, b any) int { return strings.Compare(str(a, "code")+".json", str(b, "code")+".json") })
	return stringify(obj("languages", rows, "refKeyCount", total), "")
}

// missingRefusesBadCodes rewrites the missing keys of a code that is not a
// language code into 400.
func missingRefusesBadCodes(t testing.TB, file any) int {
	const refused = `{"error":"Invalid language code"}`
	n := 0
	for _, c := range list(file) {
		escaped, isMissing := strings.CutSuffix(strings.TrimPrefix(str(c, "path"), "/api/panel/languages/"), "/missing")
		code, err := url.PathUnescape(escaped)
		if !isMissing || err != nil || ValidCode(code) || goMuxRedirects(str(c, "path")) {
			continue
		}
		if answerPanel(c, 400, refused) {
			n++
		}
	}
	return n
}

// --- the request language (L1, L2, L4) ---

// pickRules are the rules of the request language: Node's (the zero
// value) and the fixes that changed them.
type pickRules struct {
	// loadedOnly: only a loaded language counts, no inherited name (L1).
	loadedOnly bool
	// textOnly: a query or cookie value counts only when it is a string
	// (L2).
	textOnly bool
	// skipUnknown: a value that is no language gives way to the next
	// source instead of to the default language (L4).
	skipUnknown bool
	// regional: Accept-Language tags find the language they mean
	// (regionalLanguage) before falling back to the part before the dash.
	regional bool
}

// referencePick is the request language of one vector of pick.json,
// written out by hand under the rules, on b's languages. Under the zero
// rules it gives Node's answers (TestRequestLanguageLikeNode checks that).
// It returns the language, the Set-Cookie value or "", and the error
// message of a request that fails.
func referencePick(b *Bundle, c any, rules pickRules, now time.Time) (lang, setCookie, throws string) {
	has := func(name string) bool {
		if _, ok := b.translations[name]; ok {
			return true
		}
		return !rules.loadedOnly && nodeInheritedNames[name]
	}
	given := func(v any) bool {
		if _, isText := v.(string); rules.textOnly && !isText {
			return false
		}
		return v != undefined && truthy(v)
	}

	query := qsParam(str(c, "query"), "lang")
	var cookie any = undefined
	if header, ok := at(c, "cookie").(string); ok {
		raw := toBytes(header)
		if value, found := cookieValue(latin1(raw), len(raw), CookieName); found {
			cookie = value
			if strings.HasPrefix(value, "j:") {
				if parsed, err := parseJSON(value[2:]); err == nil && truthy(parsed) {
					cookie = parsed
				}
			}
		}
	}
	accept := ""
	if header, ok := at(c, "accept").(string); ok {
		accept = toBytes(header)
	}

	// query, preference, cookie, Accept-Language, default: Node takes the
	// first given one and the default when that is no language
	var sources []any
	if given(query) {
		sources = append(sources, query)
	}
	if flag(c, "hasPref") && str(c, "pref") != "" {
		sources = append(sources, str(c, "pref"))
	}
	if given(cookie) {
		sources = append(sources, cookie)
	}
	pick := nodeAcceptedLanguage
	if rules.regional {
		pick = acceptedLanguage
	}
	if picked := pick(has, accept); picked != "" {
		sources = append(sources, picked)
	}
	lang = str(c, "def")
	for _, source := range sources {
		name, ok := jsString(source)
		if !ok {
			return "", "", ErrNotText.Error()
		}
		if has(name) {
			lang = name
			break
		}
		if !rules.skipUnknown {
			break
		}
	}
	if given(query) {
		if name, _ := jsString(query); has(name) {
			value := name
			if isObjectLike(query) {
				value = "j:" + stringify(query, "")
			}
			setCookie = LangCookie(value, false, now)
		}
	}
	return lang, setCookie, ""
}

// nodeAcceptedLanguage is acceptedLanguage under Node's rules: the full
// tag as written, then the part before the first dash.
func nodeAcceptedLanguage(has func(string) bool, header string) string {
	if header == "" {
		return ""
	}
	var list []acceptEntry
	for _, item := range strings.Split(latin1(header), ",") {
		parts := strings.Split(jsTrim(item), ";")
		raw := jsTrim(parts[0])
		code, _, _ := strings.Cut(raw, "-")
		q := 1.0
		if len(parts) > 1 && parts[1] != "" {
			q = math.NaN()
			if _, value, found := strings.Cut(parts[1], "="); found {
				value, _, _ = strings.Cut(value, "=")
				q = parseFloat(value)
			}
		}
		list = append(list, acceptEntry{raw, code, q})
	}
	v8Sort(list, func(a, b acceptEntry) float64 {
		d := b.q - a.q
		if math.IsNaN(d) {
			return 0
		}
		return d
	})
	for _, e := range list {
		if has(e.raw) {
			return e.raw
		}
		if has(e.code) {
			return e.code
		}
	}
	return ""
}

// pickWith rewrites the vectors of pick.json to the answers under rules.
func pickWith(rules pickRules) func(t testing.TB, file any) int {
	return func(t testing.TB, file any) int {
		b, _ := loaded(t, copyDir(t, realLangDir), "en")
		now := time.UnixMilli(int64(num(file, "now")))
		n := 0
		for _, c := range list(file, "vectors") {
			lang, cookie, throws := referencePick(b, c, rules, now)
			cookies := []any{}
			if cookie != "" {
				cookies = []any{cookie}
			}
			var langValue, throwsValue any = lang, nil
			if throws != "" {
				langValue, throwsValue = nil, throws
			}
			if setAll(c, "lang", langValue, "throws", throwsValue, "setCookie", cookies) {
				n++
			}
		}
		return n
	}
}

// --- texts the same as English (#390) ---

// englishCopiesCounted rewrites the translations page's answers whose
// only difference is the counting of the texts the same as English: what
// the console answers counting them as Node did must be the vector, which
// then becomes what it answers now.
func englishCopiesCounted(t testing.TB, file any) int {
	n := 0
	for _, c := range list(file) {
		if goMuxRedirects(str(c, "path")) {
			continue
		}
		dir := panelFolder(t, c)
		node, now := panelAnswerCounting(t, dir, c, true), panelAnswerCounting(t, dir, c, false)
		if node.status != int(num(c, "status")) || now.body == node.body {
			continue
		}
		if node.body != str(c, "body") {
			continue
		}
		if answerPanel(c, now.status, now.body) {
			n++
		}
	}
	return n
}

// --- the direction in the translations page's list ---

// listDirectionLikeTheConsole rewrites the overviews whose only
// difference is the direction of a language: what the console answers
// with Node's reading of it must be the vector, which then becomes what
// it answers now.
func listDirectionLikeTheConsole(t testing.TB, file any) int {
	n := 0
	for _, c := range list(file) {
		if !isOverview(c) {
			continue
		}
		dir := panelFolder(t, c)
		answerWith := func(node bool) answer {
			h, _, _ := handlersFor(t, dir, time.Now())
			h.nodeDirection = node
			h.nodeCoverageName = true
			srv := httptest.NewServer(routes(h))
			defer srv.Close()
			return do(t, srv.URL, str(c, "method"), str(c, "path"), nil, nil, 0)
		}
		node, now := answerWith(true), answerWith(false)
		if node.status != int(num(c, "status")) || node.body != str(c, "body") || now.body == node.body {
			continue
		}
		if answerPanel(c, now.status, now.body) {
			n++
		}
	}
	return n
}

// --- the name of the coverage in the translations page's list ---

// coveragePercentNamed rewrites the overviews to name the coverage
// coverage_percent: what the console answers with Node's name must be the
// vector, which then becomes what it answers now.
func coveragePercentNamed(t testing.TB, file any) int {
	n := 0
	for _, c := range list(file) {
		if !isOverview(c) {
			continue
		}
		dir := panelFolder(t, c)
		answerWith := func(nodeName bool) answer {
			h, _, _ := handlersFor(t, dir, time.Now())
			h.nodeCoverageName = nodeName
			srv := httptest.NewServer(routes(h))
			defer srv.Close()
			return do(t, srv.URL, str(c, "method"), str(c, "path"), nil, nil, 0)
		}
		node, now := answerWith(true), answerWith(false)
		if node.status != int(num(c, "status")) || now.body == node.body {
			continue
		}
		if node.body != str(c, "body") {
			continue
		}
		if answerPanel(c, now.status, now.body) {
			n++
		}
	}
	return n
}

// --- the validation report's coverage as a number ---

// coveragePercentInReport rewrites a validation report (JSON text) from
// Node's coverage text to coverage_percent, a number or null for "NaN", at
// the same place in the report.
func coveragePercentInReport(t testing.TB, report string) string {
	if report == "" {
		return report
	}
	r, ok := mustParse(t, report).(*Object)
	if !ok {
		return report
	}
	v, _ := r.Get("coverage")
	text, isText := v.(string)
	if !isText {
		return report
	}
	out := NewObject()
	for _, k := range r.Keys() {
		if k != "coverage" {
			value, _ := r.Get(k)
			out.Set(k, value)
			continue
		}
		if text == "NaN" {
			out.Set("coverage_percent", nil)
			continue
		}
		f, err := strconv.ParseFloat(text, 64)
		if err != nil {
			t.Fatalf("coverage %q in %s", text, report)
		}
		out.Set("coverage_percent", f)
	}
	return stringify(out, "")
}

func coveragePercentInSnapshots(t testing.TB, file any) int {
	n := 0
	snapshot := at(file, "snapshot").(*Object)
	for _, code := range snapshot.Keys() {
		entry := at(snapshot, code)
		if _, has := entry.(*Object).Get("validate"); !has {
			continue
		}
		if setIf(entry, "validate", coveragePercentInReport(t, str(entry, "validate"))) {
			n++
		}
	}
	return n
}

func coveragePercentForEveryDefault(t testing.TB, file any) int {
	n := 0
	for _, def := range file.(*Object).Keys() {
		n += coveragePercentInSnapshots(t, at(file, def))
	}
	return n
}

func coveragePercentInRoutes(t testing.TB, file any) int {
	n := 0
	etags := map[string]string{}
	for _, c := range list(file, "vectors") {
		if str(c, "method") != "GET" || num(c, "status") != 200 || !strings.HasPrefix(str(c, "path"), "/api/i18n/validate/") {
			continue
		}
		answer := mustParse(t, str(c, "body"))
		data := at(answer, "data")
		answer.(*Object).Set("data", mustParse(t, coveragePercentInReport(t, stringify(data, ""))))
		body := stringify(answer, "")
		if setAll(c, "body", body, "etag", httpx.ETag([]byte(body))) {
			n++
			if len(strs(c, "removeFiles")) == 0 && len(list(c, "before")) == 0 {
				etags[str(c, "path")] = str(c, "etag")
			}
		}
	}
	// A HEAD answer has the ETag of the GET answer's body
	for _, c := range list(file, "vectors") {
		if etag, ok := etags[str(c, "path")]; ok && str(c, "method") == "HEAD" && len(strs(c, "removeFiles")) == 0 && setIf(c, "etag", etag) {
			n++
		}
	}
	return n
}
