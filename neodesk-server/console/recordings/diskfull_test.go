package recordings

import (
	"context"
	"errors"
	"testing"
)

// TestRecordingsLeaveRoomOnTheDisk: with less than MinFree left on the disk of
// their folder, or a twentieth of a smaller disk, no recording starts and one
// that runs takes no more, as with a full storage. A disk that doesn't say how
// full it is takes them. It is asked once in a few seconds.
func TestRecordingsLeaveRoomOnTheDisk(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, _ string) {
		ctx := context.Background()
		var free, size int64 = MinFree, 1 << 40
		var failed error
		asked := 0
		s.disk = func(string) (int64, int64, error) { asked++; return free, size, failed }
		r := begin(t, s, Start{DeviceID: "PC1"})
		if _, err := s.AddPiece(ctx, r, 0, []byte("one"), 0); err != nil {
			t.Fatalf("a piece with room left: %v", err)
		}
		if asked != 1 {
			t.Errorf("the disk was asked %d times at once, want once", asked)
		}
		c.add(diskRoomFor)
		free = MinFree - 1
		if _, err := s.AddPiece(ctx, r, 3, []byte("two"), 0); !errors.Is(err, ErrStorageFull) {
			t.Errorf("a piece on a disk that is nearly full: %v, want %v", err, ErrStorageFull)
		}
		for _, d := range []struct {
			name       string
			free, size int64
			failed     error
			want       error
		}{
			{"nearly full", MinFree - 1, 1 << 40, nil, ErrStorageFull},
			{"small, with a twentieth left", 10 << 20, 200 << 20, nil, nil},
			{"small and nearly full", 10<<20 - 1, 200 << 20, nil, ErrStorageFull},
			{"without a size", 0, 0, nil, nil},
			{"that fails to answer", 0, 0, errors.New("no statfs here"), nil},
		} {
			c.add(diskRoomFor)
			free, size, failed = d.free, d.size, d.failed
			if err := s.Ready(ctx, "PC1"); !errors.Is(err, d.want) {
				t.Errorf("ready on a disk %s: %v, want %v", d.name, err, d.want)
			}
		}
	})
}
