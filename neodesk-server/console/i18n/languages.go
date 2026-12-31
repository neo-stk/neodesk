package i18n

import (
	"errors"
	"math"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// The translations page of the console. These routes read the files in the
// language folder directly, every *.json file and not only the known
// languages, and compare them with English and Polish together.

// errNullFile is the error of a file that holds null, in the words of
// JavaScript's Object.entries(null).
var errNullFile = errors.New("Cannot convert undefined or null to object")

// flatKeys lists the texts of a file as dot paths with their values as
// text, in file order. A repeated path keeps its first place and its last
// value.
type flatKeys struct {
	order  []string
	values map[string]string
}

func (f *flatKeys) set(key, value string) {
	if _, ok := f.values[key]; !ok {
		f.order = append(f.order, key)
	}
	f.values[key] = value
}

// flatten walks data, leaving out plural forms (PluralForm). It fails for
// null, as Object.entries(null) does.
func flatten(data any, prefix string, out *flatKeys) error {
	if data == nil {
		return errNullFile
	}
	var failed error
	entries(data, func(key string, value any) {
		if failed != nil || PluralForm(key) {
			return
		}
		full := key
		if prefix != "" {
			full = prefix + "." + key
		}
		if inner, ok := value.(*Object); ok {
			failed = flatten(inner, full, out)
			return
		}
		text := ""
		if value != nil {
			var ok bool
			if text, ok = jsString(value); !ok {
				failed = ErrNotText
				return
			}
		}
		out.set(full, text)
	})
	return failed
}

func newFlatKeys() *flatKeys { return &flatKeys{values: map[string]string{}} }

// readJSONFile reads and parses a file; a byte order mark at its start is
// dropped, as the loader drops it. message is the error in Node's words.
func (b *Bundle) readJSONFile(path string) (data any, message string, ok bool) {
	raw, err := b.readFile(path)
	if err != nil {
		return nil, nodeFSMessage(err, "read", path), false
	}
	data, err = parseJSON(strings.TrimPrefix(httpx.DecodeUTF8(raw), byteOrderMark))
	if err != nil {
		return nil, err.Error(), false
	}
	return data, "", true
}

// references are the keys of the reference languages.
type references struct {
	byCode map[string]*flatKeys
	// keys are the keys of English, then the keys only Polish has.
	keys []string
	has  map[string]bool
}

// englishCopy reports whether value, the text of key in language code, is
// the English text and so not translated yet (englishCopy of same.go).
func (refs *references) englishCopy(code, key, value string) bool {
	en := refs.byCode["en"]
	if en == nil || isMetaKey(key) {
		return false
	}
	english, ok := en.values[key]
	return ok && value != "" && englishCopy(code, value, english)
}

// loadReferences reads English and Polish. A reference file that is
// missing, broken or holds null counts with no keys.
func (h *Handlers) loadReferences() *references {
	refs := &references{byCode: map[string]*flatKeys{}, has: map[string]bool{}}
	for _, code := range []string{"en", "pl"} {
		path := filepath.Join(h.Bundle.Dir, code+".json")
		if err := h.Bundle.stat(path); err != nil {
			continue
		}
		data, _, ok := h.Bundle.readJSONFile(path)
		if !ok {
			continue
		}
		keys := newFlatKeys()
		if err := flatten(data, "", keys); err != nil {
			continue
		}
		refs.byCode[code] = keys
		for _, k := range keys.order {
			if !refs.has[k] {
				refs.has[k] = true
				refs.keys = append(refs.keys, k)
			}
		}
	}
	return refs
}

func (b *Bundle) jsonNames() ([]string, error) {
	items, err := b.readDir()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, item := range items {
		if strings.HasSuffix(item.Name(), ".json") {
			names = append(names, item.Name())
		}
	}
	return names, nil
}

func isMetaKey(key string) bool {
	return strings.HasPrefix(key, "_meta") || strings.HasPrefix(key, "meta.")
}

// PanelLanguages answers GET /api/panel/languages: every language file
// with its key counts and coverage against the reference keys
// (coverage_percent, 0 to 100), and the number of reference keys
// (ref_key_count). A text the
// same as English counts as not translated (untranslated_keys), unless the
// language writes it the same (englishCopy).
func (h *Handlers) PanelLanguages(w http.ResponseWriter, r *http.Request) {
	languages, total, err := h.panelLanguages()
	if err != nil {
		send(w, r, http.StatusInternalServerError, obj("error", "Failed to load languages"))
		return
	}
	send(w, r, http.StatusOK, obj("languages", languages, "ref_key_count", float64(total)))
}

// panelLanguages lists every language file. A file that cannot be read,
// does not parse or holds null gets a row with its error; a broken
// reference file gets one too and leaves the keys of the other reference.
func (h *Handlers) panelLanguages() ([]any, int, error) {
	refs := h.loadReferences()
	languages := []any{}
	if len(refs.keys) == 0 {
		return languages, 0, nil
	}
	names, err := h.Bundle.jsonNames()
	if err != nil {
		return nil, 0, err
	}
	total := len(refs.keys)
	for _, file := range names {
		code := strings.Replace(httpx.DecodeUTF8([]byte(file)), ".json", "", 1)
		reference := code == "en" || code == "pl"
		broken := func(message string) {
			languages = append(languages, obj(
				"code", code, "name", code, "native", code, "flag", "", "rtl", false, "needs_review", true,
				"is_reference", reference, "total_keys", 0.0, "missing_keys", float64(total), "extra_keys", 0.0,
				"empty_keys", 0.0, "coverage_percent", 0.0, "error", message, "untranslated_keys", 0.0))
		}
		data, message, ok := h.Bundle.readJSONFile(filepath.Join(h.Bundle.Dir, file))
		if !ok {
			broken(message)
			continue
		}
		keys := newFlatKeys()
		if err := flatten(data, "", keys); err != nil {
			broken(err.Error())
			continue
		}
		meta := property(data, "_meta")
		if !truthy(meta) {
			meta = property(data, "meta")
		}
		or := func(fallback any, keys ...string) any {
			for _, k := range keys {
				if v := property(meta, k); truthy(v) {
					return v
				}
			}
			return fallback
		}
		missing, extra, empty, untranslated := 0, 0, 0, 0
		for _, k := range refs.keys {
			if value, ok := keys.values[k]; !ok {
				missing++
			} else if refs.englishCopy(code, k, value) {
				untranslated++
			}
		}
		for _, k := range keys.order {
			if !refs.has[k] {
				if !isMetaKey(k) {
					extra++
				}
			} else if keys.values[k] == "" {
				empty++
			}
		}
		coverage := 100.0
		if code != "en" {
			coverage = math.Round(float64(total-missing-untranslated) / float64(total) * 100)
		}
		if reference {
			missing = 0
		}
		languages = append(languages, obj(
			"code", code, "name", or(code, "name"), "native", or(code, "native_name", "name"), "flag", or("", "flag"),
			"rtl", writtenRTL(code, meta), "needs_review", or(false, "needs_review"), "is_reference", reference,
			"total_keys", float64(len(keys.order)), "missing_keys", float64(missing), "extra_keys", float64(extra),
			"empty_keys", float64(empty), "coverage_percent", coverage, "error", nil,
			"untranslated_keys", float64(untranslated)))
	}
	return languages, total, nil
}

// PanelMissing answers GET /api/panel/languages/{code}/missing: the
// reference keys a language file lacks, with their English and Polish
// texts, the keys only it has, and the keys whose text is still the
// English one (untranslated). A code that is not a language code
// (ValidCode) is refused with 400.
func (h *Handlers) PanelMissing(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	result, status := h.panelMissing(code)
	switch {
	case status == http.StatusBadRequest:
		send(w, r, status, obj("error", "Invalid language code"))
	case status == http.StatusNotFound:
		send(w, r, status, obj("error", "Language not found"))
	case result == nil:
		send(w, r, http.StatusInternalServerError, obj("error", "Failed to analyze language"))
	default:
		send(w, r, http.StatusOK, result)
	}
}

func (h *Handlers) panelMissing(code string) (*Object, int) {
	if !ValidCode(code) {
		return nil, http.StatusBadRequest
	}
	path := filepath.Join(h.Bundle.Dir, code+".json")
	if err := h.Bundle.stat(path); err != nil {
		return nil, http.StatusNotFound
	}
	refs := h.loadReferences()
	data, _, ok := h.Bundle.readJSONFile(path)
	if !ok {
		return nil, http.StatusInternalServerError
	}
	keys := newFlatKeys()
	if err := flatten(data, "", keys); err != nil {
		return nil, http.StatusInternalServerError
	}
	text := func(lang, key string) string {
		if ref := refs.byCode[lang]; ref != nil {
			return ref.values[key]
		}
		return ""
	}
	missing := []any{}
	for _, k := range refs.keys {
		if _, ok := keys.values[k]; !ok {
			missing = append(missing, obj("key", k, "en_value", text("en", k), "pl_value", text("pl", k)))
		}
	}
	extra := []any{}
	for _, k := range keys.order {
		if !refs.has[k] && !isMetaKey(k) {
			extra = append(extra, k)
		}
	}
	untranslated := []any{}
	for _, k := range refs.keys {
		if value, ok := keys.values[k]; ok && refs.englishCopy(code, k, value) {
			untranslated = append(untranslated, obj("key", k, "en_value", value))
		}
	}
	return obj("code", code, "missing", missing, "extra", extra, "total", float64(len(refs.keys)), "untranslated", untranslated), http.StatusOK
}

// PanelFix answers POST /api/panel/languages/{code}/fix. Filling missing
// keys automatically is switched off.
func (h *Handlers) PanelFix(w http.ResponseWriter, r *http.Request) {
	send(w, r, http.StatusGone, obj("error", "Automatic language fixing is disabled. Missing keys must be translated manually in the target language."))
}
