package recordings

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// Once the storage is shareFromPercent full, a computer whose uploads take
// more than its share (shareOf) can't begin another one: ErrStorageFull, as
// with a full storage. An upload that runs goes on, and so does every other
// recording.
const shareFromPercent = 80

// shareOf is the share of a storage each of the computers with uploads has:
// one and a half equal parts, and never less than a quarter. One alone has it
// all, two have three quarters each, three have half.
func shareOf(size, computers int64) int64 {
	return max(size/4, size*3/(2*computers))
}

// Computer is a computer with what its uploads take on the storage.
type Computer struct {
	DeviceID   string `json:"device_id"`
	DeviceName string `json:"device_name"`
	Count      int64  `json:"count"`
	Bytes      int64  `json:"bytes"`
}

// shareLimit is one size recordings are held against: the recordings it
// counts, and the size with that much of them stored.
type shareLimit struct {
	where string
	args  []any
	size  func(used int64) int64
}

// shareLimits are the sizes known of the storage: the cap, over every
// recording, and for a folder what it holds and the room left on its disk.
// A bucket and a disk that doesn't say have none without a cap.
func (s *Service) shareLimits(st Storage, location string, set Settings) []shareLimit {
	var limits []shareLimit
	if set.CapBytes > 0 {
		limits = append(limits, shareLimit{size: func(int64) int64 { return set.CapBytes }})
	}
	if left, known := s.room(st); known {
		limits = append(limits, shareLimit{" AND storage = ? AND location = ?", []any{st.Kind(), location},
			func(used int64) int64 { return used + max(left, 0) }})
	}
	return limits
}

// overList is what overShare found at a time, for the storage of key.
type overList struct {
	at   time.Time
	key  string
	list []Computer
}

// overShare lists the computers whose uploads take more than their share. The
// sums are kept as long as the room on the disk (diskRoomFor).
func (s *Service) overShare(ctx context.Context, st Storage, location string, set Settings) ([]Computer, error) {
	now, key := s.now(), fmt.Sprint(set.Storage, " ", location, " ", set.CapBytes)
	s.mu.Lock()
	last := s.over
	s.mu.Unlock()
	if last.key == key && now.Sub(last.at) < diskRoomFor {
		return slices.Clone(last.list), nil
	}
	var over []Computer
	for _, l := range s.shareLimits(st, location, set) {
		var used, computers int64
		if err := s.db.QueryRow(ctx, `SELECT COALESCE(SUM(stored), 0), COUNT(DISTINCT CASE WHEN source = 'client' AND stored > 0 THEN device_id END)
			FROM recording_recordings WHERE `+notDeletingSQL+l.where, l.args...).Scan(&used, &computers); err != nil {
			return nil, fmt.Errorf("recordings: usage: %w", err)
		}
		size := l.size(used)
		if computers == 0 || used*100 < size*shareFromPercent {
			continue
		}
		bigger, err := s.uploadsOver(ctx, l, shareOf(size, computers))
		if err != nil {
			return nil, err
		}
		for _, c := range bigger {
			if !slices.ContainsFunc(over, func(o Computer) bool { return o.DeviceID == c.DeviceID }) {
				over = append(over, c)
			}
		}
	}
	s.mu.Lock()
	s.over = overList{now, key, over}
	s.mu.Unlock()
	return slices.Clone(over), nil
}

// checkShare answers ErrStorageFull for a computer of overShare.
func (s *Service) checkShare(ctx context.Context, st Storage, location string, set Settings, deviceID string) error {
	over, err := s.overShare(ctx, st, location, set)
	if err == nil && slices.ContainsFunc(over, func(c Computer) bool { return c.DeviceID == deviceID }) {
		return ErrStorageFull
	}
	return err
}

// uploadGap is the longest pause between two files of one session.
const uploadGap = time.Minute

// uploading reports whether an upload of the computer runs or ended just now.
// The app begins a new file within a session, as when the size of the picture
// changes, and that one belongs to the upload that runs.
func (s *Service) uploading(ctx context.Context, deviceID string) (bool, error) {
	var n int64
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM recording_recordings WHERE device_id = ? AND source = 'client' AND (state = ? OR ended_ms > ?)`,
		deviceID, StateRecording, s.now().Add(-uploadGap).UnixMilli()).Scan(&n); err != nil {
		return false, fmt.Errorf("recordings: running uploads: %w", err)
	}
	return n > 0, nil
}

// uploadsOver lists the computers whose uploads take more than size of the
// recordings l counts, the biggest first.
func (s *Service) uploadsOver(ctx context.Context, l shareLimit, size int64) ([]Computer, error) {
	rows, err := s.db.Query(ctx, `SELECT device_id, MAX(device_name), COUNT(*), SUM(stored) FROM recording_recordings
		WHERE `+notDeletingSQL+l.where+` AND source = 'client'
		GROUP BY device_id HAVING SUM(stored) > ? ORDER BY SUM(stored) DESC, device_id`,
		append(append([]any{}, l.args...), size)...)
	if err != nil {
		return nil, fmt.Errorf("recordings: usage: %w", err)
	}
	defer rows.Close()
	var list []Computer
	for rows.Next() {
		var c Computer
		if err := rows.Scan(&c.DeviceID, &c.DeviceName, &c.Count, &c.Bytes); err != nil {
			return nil, fmt.Errorf("recordings: usage: %w", err)
		}
		list = append(list, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("recordings: usage: %w", err)
	}
	return list, nil
}
