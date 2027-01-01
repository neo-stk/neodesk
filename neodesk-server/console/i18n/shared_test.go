package i18n

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Two bundles that load the same files hold one copy of their texts, and a
// file that changes under one of them leaves the other's texts as they were.
func TestBundlesShareTheTextsOfEqualFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(code, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, code+".json"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("en", `{"_meta":{"name":"English"},"greeting":"Hello","__proto__":{"x":1}}`)
	write("de", `{"greeting":"Hallo"}`)

	first, _ := loaded(t, dir, "en")
	second, _ := loaded(t, dir, "en")
	for _, code := range []string{"en", "de"} {
		a, b := first.Translations(code).(*Object), second.Translations(code).(*Object)
		if a == nil || a != b {
			t.Errorf("%s: the two bundles hold their own copies of the same file", code)
		}
	}
	if got := stringify(first.Translations("en"), ""); got != `{"_meta":{"name":"English"},"greeting":"Hello"}` {
		t.Errorf("the shared texts are %s", got)
	}

	if res := first.Save("de", obj("greeting", "Guten Tag")); !res.Success {
		t.Fatalf("Save: %+v", res)
	}
	if got := first.Translate("de", "greeting", nil); got != "Guten Tag" {
		t.Errorf("the saving bundle says %q", got)
	}
	if got := second.Translate("de", "greeting", nil); got != "Hallo" {
		t.Errorf("the other bundle says %q after a save it has not loaded", got)
	}
	if first.Translations("en") != second.Translations("en") {
		t.Error("saving one language gave the other language its own copy")
	}
}

// A file that cannot be parsed is read again by the next bundle: only
// parsed content is shared.
func TestABrokenFileIsNotShared(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "en.json")
	if err := os.WriteFile(path, []byte(`{"greeting":`), 0o644); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		b, l := loaded(t, dir, "en")
		if b.Has("en") {
			t.Fatal("a broken file was loaded")
		}
		if lines := l.take(); len(lines) != 2 || !strings.HasPrefix(lines[0], "Failed to load language en ") {
			t.Errorf("log lines %q, want the failure and the count", lines)
		}
	}
	if err := os.WriteFile(path, []byte(`{"greeting":"Hello"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, _ := loaded(t, dir, "en"); b.Translate("en", "greeting", nil) != "Hello" {
		t.Error("the repaired file was not loaded")
	}
}

// A file's texts are parsed again once no bundle holds them: the table of
// shared texts keeps nothing alive.
func TestSharedTextsAreFreedWithTheirBundles(t *testing.T) {
	raw := []byte(`{"only":"in TestSharedTextsAreFreedWithTheirBundles"}`)
	key := contentKey(sha256.Sum256(raw))
	held := func() bool {
		parsedFiles.Lock()
		defer parsedFiles.Unlock()
		_, ok := parsedFiles.byContent[key]
		return ok
	}
	func() {
		parsed, err := parseFile(raw)
		if err != nil || !held() {
			t.Fatalf("parseFile: %v, in the table: %v", err, held())
		}
		again, _ := parseFile(raw)
		if again != parsed {
			t.Error("the same bytes were parsed twice while their texts were held")
		}
		runtime.KeepAlive(parsed)
	}()
	// The table's entry goes in a cleanup, which runs on its own goroutine
	// after a collection.
	for deadline := time.Now().Add(10 * time.Second); held() && time.Now().Before(deadline); {
		runtime.GC()
		time.Sleep(time.Millisecond)
	}
	if !held() {
		parsed, err := parseFile(raw)
		if err != nil || !held() {
			t.Errorf("parseFile after the texts were freed: %v, in the table: %v", err, held())
		}
		runtime.KeepAlive(parsed)
		return
	}
	t.Error("the table still lists texts no bundle holds")
}
