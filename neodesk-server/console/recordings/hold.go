package recordings

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/anylist"
)

// A legal hold keeps a recording: while it holds, the retention skips the
// recording and Delete refuses it (ErrHeld), until an account with
// recording.hold lifts it. The hold is the columns hold_ms (when it was
// set; NULL or 0 for none), hold_reason, hold_by and hold_by_id of
// recording_recordings.

// MaxHoldReason is the longest reason of a hold, in characters.
const MaxHoldReason = 500

// heldSQL and notHeldSQL select the recordings with and without a hold.
const (
	heldSQL    = `COALESCE(hold_ms, 0) > 0`
	notHeldSQL = `COALESCE(hold_ms, 0) = 0`
)

// HoldReason is the reason as one line: control characters and runs of
// white space become one space, invisible format characters go. ok is
// false for an empty reason or one longer than MaxHoldReason.
func HoldReason(raw string) (string, bool) {
	var b strings.Builder
	space := false
	for _, c := range raw {
		if unicode.IsSpace(c) || unicode.IsControl(c) {
			space = b.Len() > 0
			continue
		}
		if unicode.Is(unicode.Cf, c) {
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(c)
	}
	out := b.String()
	n := utf8.RuneCountInString(out)
	return out, n > 0 && n <= MaxHoldReason
}

// HoldBy is the account that sets a hold.
type HoldBy struct {
	Name string
	ID   int64
}

// Hold puts a legal hold on a recording, or gives a held recording a new
// reason (the time and the account of the hold become this one's). It
// answers the recording as it is now and whether it was held before.
// ErrHoldReason for a reason HoldReason refuses.
func (s *Service) Hold(ctx context.Context, r *Recording, reason string, by HoldBy) (*Recording, bool, error) {
	reason, ok := HoldReason(reason)
	if !ok {
		return nil, false, ErrHoldReason
	}
	unlock := s.lock(r.ID)
	defer unlock()
	cur, err := s.Get(ctx, r.ID)
	if err != nil {
		return nil, false, err
	}
	var byID any
	if by.ID != 0 {
		byID = by.ID
	}
	// Another console may have deleted it since it was read: then there is
	// nothing left to hold, and the Get below answers ErrNotFound
	_, err = s.db.Exec(ctx, `UPDATE recording_recordings SET hold_ms = ?, hold_reason = ?, hold_by = ?, hold_by_id = ? WHERE id = ? AND `+notDeletingSQL,
		s.now().UnixMilli(), reason, truncate(by.Name, 200), byID, r.ID)
	if err != nil {
		return nil, false, fmt.Errorf("recordings: hold: %w", err)
	}
	now, err := s.Get(ctx, r.ID)
	return now, cur.Held, err
}

// Release lifts the legal hold of a recording and answers the recording
// as it was under the hold. ErrNotHeld when it has none.
func (s *Service) Release(ctx context.Context, r *Recording) (*Recording, error) {
	unlock := s.lock(r.ID)
	defer unlock()
	cur, err := s.Get(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	if !cur.Held {
		return nil, ErrNotHeld
	}
	_, err = s.db.Exec(ctx, `UPDATE recording_recordings SET hold_ms = NULL, hold_reason = '', hold_by = '', hold_by_id = NULL WHERE id = ?`, r.ID)
	if err != nil {
		return nil, fmt.Errorf("recordings: release: %w", err)
	}
	return cur, nil
}

// Held answers the recordings among ids that are under a legal hold, in
// no particular order. IDs that are no recording are left out.
func (s *Service) Held(ctx context.Context, ids []string) ([]*Recording, error) {
	out := []*Recording{}
	for len(ids) > 0 {
		n := min(len(ids), 500)
		part := ids[:n]
		ids = ids[n:]
		args := anylist.Of(part)
		list, err := s.query(ctx, `WHERE `+heldSQL+` AND id IN (`+strings.TrimSuffix(strings.Repeat("?, ", len(part)), ", ")+`)`, args...)
		if err != nil {
			return nil, err
		}
		out = append(out, list...)
	}
	return out, nil
}
