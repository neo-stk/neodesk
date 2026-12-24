package db

import "testing"

func TestPrivateRowsChangeOnlyAsExpected(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		step := func(what string, want bool, got bool, err error) {
			t.Helper()
			if err != nil || got != want {
				t.Fatalf("%s: %v, %v", what, got, err)
			}
		}
		if got, err := store.GetPrivate("k"); got != "" || err != nil {
			t.Fatalf("an absent row reads %q, %v", got, err)
		}
		done, err := store.CompareAndSwapPrivate("k", "", "x")
		step("swap of an absent row", false, done, err)
		done, err = store.InsertPrivate("k", "a")
		step("insert", true, done, err)
		done, err = store.InsertPrivate("k", "b")
		step("insert over a row", false, done, err)
		done, err = store.CompareAndSwapPrivate("k", "b", "c")
		step("swap of another value", false, done, err)
		done, err = store.CompareAndSwapPrivate("k", "a", "c")
		step("swap", true, done, err)
		if got, _ := store.GetPrivate("k"); got != "c" {
			t.Fatalf("the row holds %q", got)
		}
	})
}
