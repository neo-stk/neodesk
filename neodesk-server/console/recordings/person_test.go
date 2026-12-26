package recordings

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// ofAccount is a finished recording of a session the account ran.
func ofAccount(t *testing.T, s *Service, user int64, name string) *Recording {
	t.Helper()
	ctx := context.Background()
	r := begin(t, s, Start{DeviceID: "111", OrgID: "acme", UserID: &user, Username: name})
	if _, err := s.AddPiece(ctx, r, 0, []byte("x"), 0); err != nil {
		t.Fatal(err)
	}
	r, err := s.Finish(ctx, r, StateFinished, "closed", 1000)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestEraseAccountStopsAtHolds: a held recording of the account stops
// EraseAccount with the held list and nothing changes; without holds the
// account's recordings are deleted or lose the account, and other
// accounts' recordings stay.
func TestEraseAccountStopsAtHolds(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		a := ofAccount(t, s, 5, "olga")
		c.add(time.Minute)
		b := ofAccount(t, s, 5, "olga")
		other := ofAccount(t, s, 6, "ben")
		hold(t, s, b, "Case 1")
		for _, del := range []bool{true, false} {
			_, err := s.EraseAccount(ctx, 5, del)
			var held *HeldError
			if !errors.As(err, &held) || len(held.Held) != 1 || held.Held[0].ID != b.ID {
				t.Fatalf("delete %v with a held recording: %v", del, err)
			}
			for _, r := range []*Recording{a, b} {
				got, err := s.Get(ctx, r.ID)
				if err != nil || got.UserID == nil || *got.UserID != 5 || got.Username != "olga" {
					t.Fatalf("a refused erasure changed %s: %+v %v", r.ID, got, err)
				}
			}
		}
		if _, err := s.Release(ctx, b); err != nil {
			t.Fatal(err)
		}
		n, err := s.EraseAccount(ctx, 5, false)
		if err != nil || n != 2 {
			t.Fatalf("keep: %d %v", n, err)
		}
		for _, r := range []*Recording{a, b} {
			got, err := s.Get(ctx, r.ID)
			if err != nil || got.UserID != nil || got.Username != "" {
				t.Fatalf("kept %s still names the account: %+v %v", r.ID, got, err)
			}
		}
		if got, _ := s.Get(ctx, other.ID); got.UserID == nil || *got.UserID != 6 || got.Username != "ben" {
			t.Fatalf("another account's recording changed: %+v", got)
		}
	})
}

// TestEraseAccountMakesHoldsWait: a hold asked for between EraseAccount's
// hold check and its change waits until the recordings are done, so it
// finds a deleted recording gone, or a kept one without the account; it
// never lets the erasure delete or unname a held recording.
func TestEraseAccountMakesHoldsWait(t *testing.T) {
	for _, del := range []bool{true, false} {
		name := map[bool]string{true: "delete", false: "keep"}[del]
		t.Run(name, func(t *testing.T) {
			each(t, func(t *testing.T, s *Service, c *clock, dir string) {
				ctx := context.Background()
				r := ofAccount(t, s, 5, "olga")
				done := make(chan error, 1)
				s.afterHoldCheck = func() {
					go func() {
						_, _, err := s.Hold(ctx, r, "Case 2", HoldBy{Name: "anna", ID: 7})
						done <- err
					}()
					select {
					case err := <-done:
						t.Errorf("a hold went through between the check and the erasure: %v", err)
						done <- err
					case <-time.After(300 * time.Millisecond):
					}
				}
				n, err := s.EraseAccount(ctx, 5, del)
				if err != nil || n != 1 {
					t.Fatalf("erase: %d %v", n, err)
				}
				holdErr := <-done
				got, getErr := s.Get(ctx, r.ID)
				if del {
					if holdErr == nil || getErr == nil {
						t.Fatalf("the deleted recording took the hold: hold %v, read %+v", holdErr, got)
					}
					return
				}
				if holdErr != nil || getErr != nil || !got.Held || got.UserID != nil || got.Username != "" {
					t.Fatalf("kept: hold %v, read %+v %v", holdErr, got, getErr)
				}
			})
		})
	}
}

// TestEraseAccountStopsAtAHoldOfAnotherConsole: a hold another console on
// the same database sets after the hold check undoes the whole erasure of
// the recordings, the ones before it too.
func TestEraseAccountStopsAtAHoldOfAnotherConsole(t *testing.T) {
	for _, del := range []bool{true, false} {
		name := map[bool]string{true: "delete", false: "keep"}[del]
		t.Run(name, func(t *testing.T) {
			each(t, func(t *testing.T, s *Service, c *clock, dir string) {
				ctx := context.Background()
				other := New(s.db, Options{KeyPath: filepath.Join(dir, KeyFileName), DefaultFolder: filepath.Join(dir, "recordings"), Now: c.now})
				first, second := ofAccount(t, s, 5, "olga"), ofAccount(t, s, 5, "olga")
				s.afterHoldCheck = func() { hold(t, other, second, "case") }
				_, err := s.EraseAccount(ctx, 5, del)
				var held *HeldError
				if !errors.As(err, &held) || len(held.Held) != 1 || held.Held[0].ID != second.ID {
					t.Fatalf("erase with a hold set meanwhile: %v", err)
				}
				for _, r := range []*Recording{first, second} {
					got, err := s.Get(ctx, r.ID)
					if err != nil || got.Username != "olga" {
						t.Fatalf("recording %s: %+v %v", r.ID, got, err)
					}
					readAll(t, s, r.ID)
				}
			})
		})
	}
}
