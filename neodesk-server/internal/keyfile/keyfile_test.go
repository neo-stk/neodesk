package keyfile

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSeveralAtOnceGetOneKey(t *testing.T) {
	t.Run("no file", func(t *testing.T) { atOnce(t, false) })
	t.Run("an empty file", func(t *testing.T) { atOnce(t, true) })
}

func atOnce(t *testing.T, empty bool) {
	emptyWait = 5 * time.Millisecond
	t.Cleanup(func() { emptyWait = time.Second })
	for range 150 {
		dir := t.TempDir()
		path := filepath.Join(dir, "key")
		if empty {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		keys, errs := make([][]byte, 8), make([]error, 8)
		var wg sync.WaitGroup
		for i := range keys {
			wg.Add(1)
			go func() { defer wg.Done(); keys[i], errs[i] = Load(path) }()
		}
		wg.Wait()
		for i := range keys {
			if errs[i] != nil || !bytes.Equal(keys[i], keys[0]) {
				t.Fatalf("load %d: %v, same key: %v", i, errs[i], bytes.Equal(keys[i], keys[0]))
			}
		}
		if names, _ := os.ReadDir(dir); len(names) != 1 {
			t.Fatalf("left %v", names)
		}
		if info, _ := os.Stat(path); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", info.Mode())
		}
	}
}

func TestEmptyFileGetsAKeyAndADamagedOneStays(t *testing.T) {
	emptyWait = 10 * time.Millisecond
	t.Cleanup(func() { emptyWait = time.Second })
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := Load(path); err != nil || !bytes.Equal(again, key) {
		t.Fatalf("the next load gets another key (%v)", err)
	}

	// A process that stopped while it filled the file left its key
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	left := strings.Repeat("ab", Size)
	if err := os.WriteFile(path+".next", []byte(left+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if key, err := Load(path); err != nil || hex.EncodeToString(key) != left {
		t.Fatalf("the key that was left is not used: %x (%v)", key, err)
	}

	if err := os.WriteFile(path, []byte("abcd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("a file with half a key was taken")
	}
	if text, _ := os.ReadFile(path); string(text) != "abcd\n" {
		t.Fatal("a file with something in it was replaced")
	}
}
