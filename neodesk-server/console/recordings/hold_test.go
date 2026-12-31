package recordings

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// finished is a finished recording of a device in an organization.
func finished(t *testing.T, s *Service, device, org string) *Recording {
	t.Helper()
	return finishedOf(t, s, Start{DeviceID: device, OrgID: org})
}

// finishedOf is a finished recording with one piece on the storage.
func finishedOf(t *testing.T, s *Service, start Start) *Recording {
	t.Helper()
	ctx := context.Background()
	r := begin(t, s, start)
	if _, err := s.AddPiece(ctx, r, 0, []byte("x"), 0); err != nil {
		t.Fatal(err)
	}
	r, err := s.Finish(ctx, r, StateFinished, "closed", 1000)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func hold(t *testing.T, s *Service, r *Recording, reason string) *Recording {
	t.Helper()
	now, _, err := s.Hold(context.Background(), r, reason, HoldBy{Name: "anna", ID: 7})
	if err != nil {
		t.Fatal(err)
	}
	return now
}

// TestHoldKeepsTheRecording: a held recording carries its hold (when,
// why, who), refuses Delete with ErrHeld and keeps its pieces; a second
// hold changes the reason and says it was held; Release lifts it, and
// Delete works again.
func TestHoldKeepsTheRecording(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		r := finished(t, s, "111", "acme")
		if r.Held || r.HoldMS != nil {
			t.Fatalf("a new recording is held: %+v", r)
		}
		now, was, err := s.Hold(ctx, r, "  Case 2026-17,\n\tkeep  for court ", HoldBy{Name: "anna", ID: 7})
		if err != nil {
			t.Fatal(err)
		}
		if was {
			t.Fatal("the first hold says the recording was held")
		}
		if !now.Held || now.HoldMS == nil || int64(*now.HoldMS) != c.now().UnixMilli() ||
			now.HoldReason != "Case 2026-17, keep for court" || now.HoldBy != "anna" || now.HoldByID == nil || *now.HoldByID != 7 {
			t.Fatalf("held: %+v", now)
		}
		got, _ := s.Get(ctx, r.ID)
		if !got.Held || got.HoldReason != "Case 2026-17, keep for court" {
			t.Fatalf("read again: %+v", got)
		}
		// r is the recording as it was before the hold: Delete reads it again
		if err := s.Delete(ctx, r); !errors.Is(err, ErrHeld) {
			t.Fatalf("delete of a held recording: %v", err)
		}
		if _, err := s.Get(ctx, r.ID); err != nil {
			t.Fatalf("the refused delete removed the row: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "recordings", r.ID)); err != nil {
			t.Fatalf("the refused delete removed the pieces: %v", err)
		}
		if data := readAll(t, s, r.ID); string(data) != "x" {
			t.Fatalf("the held recording reads %q", data)
		}

		c.add(time.Hour)
		now, was, err = s.Hold(ctx, r, "Case 2026-18", HoldBy{Name: "ben", ID: 8})
		if err != nil || !was || now.HoldReason != "Case 2026-18" || now.HoldBy != "ben" {
			t.Fatalf("a new reason: %+v was %v err %v", now, was, err)
		}

		before, err := s.Release(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		if before.HoldReason != "Case 2026-18" {
			t.Fatalf("release answers %+v", before)
		}
		got, _ = s.Get(ctx, r.ID)
		if got.Held || got.HoldMS != nil || got.HoldReason != "" || got.HoldBy != "" || got.HoldByID != nil {
			t.Fatalf("after release: %+v", got)
		}
		if _, err := s.Release(ctx, r); !errors.Is(err, ErrNotHeld) {
			t.Fatalf("a second release: %v", err)
		}
		if err := s.Delete(ctx, r); err != nil {
			t.Fatalf("delete after release: %v", err)
		}
		if _, err := s.Get(ctx, r.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("after delete: %v", err)
		}
	})
}

// TestHoldOfAnotherConsoleKeepsTheRecording: a hold another console on the
// same database sets right after Delete looked for one keeps the recording
// whole, and a recording Delete has marked takes no hold any more.
func TestHoldOfAnotherConsoleKeepsTheRecording(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		other := New(s.db, Options{KeyPath: filepath.Join(dir, KeyFileName), DefaultFolder: filepath.Join(dir, "recordings"), Now: c.now})
		r := finished(t, s, "111", "acme")
		s.afterHoldCheck = func() { hold(t, other, r, "case") }
		if err := s.Delete(ctx, r); !errors.Is(err, ErrHeld) {
			t.Fatalf("delete with a hold set meanwhile: %v", err)
		}
		if data := readAll(t, s, r.ID); string(data) != "x" {
			t.Fatalf("the held recording reads %q", data)
		}

		s.afterHoldCheck = nil
		gone := finished(t, s, "111", "acme")
		if marked, err := s.markDeleting(ctx, s.db, gone.ID); err != nil || !marked {
			t.Fatalf("mark: %v %v", marked, err)
		}
		if _, _, err := other.Hold(ctx, gone, "case", HoldBy{Name: "anna"}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a hold on a recording that is being deleted: %v", err)
		}
	})
}

// TestHoldNeedsAReason: an empty reason, one of white space only and one
// over 500 characters are refused; 500 characters are taken.
func TestHoldNeedsAReason(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		r := finished(t, s, "111", "acme")
		for _, reason := range []string{"", " \n\t ", "​", strings.Repeat("ä", 501)} {
			if _, _, err := s.Hold(ctx, r, reason, HoldBy{Name: "anna"}); !errors.Is(err, ErrHoldReason) {
				t.Fatalf("reason %q: %v", reason, err)
			}
		}
		if got, _ := s.Get(ctx, r.ID); got.Held {
			t.Fatal("a refused hold holds")
		}
		now, _, err := s.Hold(ctx, r, strings.Repeat("ä", 500), HoldBy{Name: "anna"})
		if err != nil || !now.Held || now.HoldByID != nil {
			t.Fatalf("500 characters: %+v %v", now, err)
		}
	})
}

// TestSweepKeepsHeldRecordings: a held recording past its retention
// stays, and the others go even when more held recordings are past the
// retention than one sweep deletes.
func TestSweepKeepsHeldRecordings(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		old := sweepBatch
		sweepBatch = 2
		t.Cleanup(func() { sweepBatch = old })
		days := int64(10)
		if err := s.SetRule(ctx, Rule{Scope: ScopeOrg, ScopeID: "acme", RetentionDays: &days}); err != nil {
			t.Fatal(err)
		}
		// three held, the oldest first, then two without a hold
		var held []string
		for i := 0; i < 3; i++ {
			held = append(held, hold(t, s, finished(t, s, "111", "acme"), "case").ID)
			c.add(time.Minute)
		}
		free := []string{finished(t, s, "111", "acme").ID}
		c.add(time.Minute)
		free = append(free, finished(t, s, "111", "acme").ID)
		c.add(11 * 24 * time.Hour)

		res, err := s.Sweep(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var expired []string
		for _, r := range res.Expired {
			expired = append(expired, r.ID)
		}
		sort.Strings(expired)
		sort.Strings(free)
		if strings.Join(expired, ",") != strings.Join(free, ",") {
			t.Fatalf("expired %v, want %v", expired, free)
		}
		for _, id := range held {
			if got, err := s.Get(ctx, id); err != nil || !got.Held {
				t.Fatalf("held recording %s after the sweep: %v", id, err)
			}
			if _, err := os.Stat(filepath.Join(dir, "recordings", id)); err != nil {
				t.Fatalf("pieces of held recording %s: %v", id, err)
			}
		}

		// Lifted, the hold no longer keeps it
		if _, err := s.Release(ctx, &Recording{ID: held[0]}); err != nil {
			t.Fatal(err)
		}
		res, err = s.Sweep(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Expired) != 1 || res.Expired[0].ID != held[0] {
			t.Fatalf("after release, expired %v", res.Expired)
		}
	})
}

// TestHeldAndTheListFilter: Held answers the held recordings among the
// IDs it is given; the list filter takes held, not held or both.
func TestHeldAndTheListFilter(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		a := hold(t, s, finished(t, s, "111", "acme"), "case")
		c.add(time.Minute)
		b := finished(t, s, "222", "acme")
		c.add(time.Minute)
		d := hold(t, s, finished(t, s, "333", "acme"), "case")

		list, err := s.Held(ctx, []string{a.ID, b.ID, "0123456789abcdef"})
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 1 || list[0].ID != a.ID || !list[0].Held {
			t.Fatalf("Held: %+v", list)
		}
		if list, err := s.Held(ctx, nil); err != nil || len(list) != 0 {
			t.Fatalf("Held of none: %v %v", list, err)
		}

		yes, no := true, false
		for _, tc := range []struct {
			name string
			held *bool
			want []string
		}{
			{"both", nil, []string{d.ID, b.ID, a.ID}},
			{"held", &yes, []string{d.ID, a.ID}},
			{"not held", &no, []string{b.ID}},
		} {
			list, total, err := s.List(ctx, Filter{Held: tc.held})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range list {
				got = append(got, r.ID)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") || total != len(tc.want) {
				t.Fatalf("%s: got %v (%d), want %v", tc.name, got, total, tc.want)
			}
		}
	})
}
