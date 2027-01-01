package kit_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The route groups answer errors in the request language (#386): no
// kit.Fail or kit.FailCode gets an English sentence, and every key the
// console's Go code names in kit.T, kit.FailKey and kit.FailKeyed is in the
// language files, in German with a text of its own.

var (
	// literalFail is a kit.Fail or kit.FailCode whose message is a string
	// with a space in it, a sentence; one-word codes like "not_found" are
	// codes clients read.
	literalFail = regexp.MustCompile(`kit\.Fail(?:Code)?\(w, r, [^,]+, (?:fmt\.Sprintf\()?"[^"]* [^"]*"`)
	// tKey is the key of a kit.T or kit.FailKey call, not one the code
	// completes ("settings.signin.check_"+name).
	tKey = regexp.MustCompile(`kit\.(?:T\(r|FailKey\(w, r, [^,]+), "([a-z_]+(?:\.[a-z0-9_]+)+)"\s*[,)]`)
	// keyed are the two halves of a kit.FailKeyed call's key.
	keyed = regexp.MustCompile(`kit\.FailKeyed\(w, r, [^,]+, "([a-z0-9_.]+\.)", "([a-z0-9_]+)"\)`)
)

func goSources(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		raw, err := os.ReadFile(path)
		out[filepath.ToSlash(path)] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRouteErrorsAreNoEnglishSentences(t *testing.T) {
	sources := goSources(t, filepath.Join("..", "routes"))
	if len(sources) < 100 {
		t.Fatalf("only %d route files found", len(sources))
	}
	for path, code := range sources {
		for i, line := range strings.Split(code, "\n") {
			if literalFail.MatchString(line) {
				t.Errorf("%s:%d answers an English sentence, give it a language key: %s", path, i+1, strings.TrimSpace(line))
			}
		}
	}
}

func flatTexts(prefix string, v any, out map[string]string) {
	switch x := v.(type) {
	case map[string]any:
		for k, inner := range x {
			key := k
			if prefix != "" {
				key = prefix + "." + k
			}
			flatTexts(key, inner, out)
		}
	case string:
		out[prefix] = x
	}
}

func langTexts(t *testing.T, code string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "static", "files", "lang", code+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	flatTexts("", tree, out)
	return out
}

func TestRouteErrorKeysAreInTheLanguageFiles(t *testing.T) {
	en, de := langTexts(t, "en"), langTexts(t, "de")
	keys := 0
	for path, code := range goSources(t, filepath.Join("..", "routes")) {
		for _, m := range append(tKey.FindAllStringSubmatch(code, -1), keyed.FindAllStringSubmatch(code, -1)...) {
			key := strings.Join(m[1:], "")
			keys++
			if _, ok := en[key]; !ok {
				t.Errorf("%s: kit.T key %s is not in en.json", path, key)
				continue
			}
			if strings.HasPrefix(key, "api_errors.") && de[key] == en[key] {
				t.Errorf("%s: %s is English in de.json: %q", path, key, de[key])
			}
		}
	}
	if keys < 500 {
		t.Errorf("only %d keys found", keys)
	}
}
