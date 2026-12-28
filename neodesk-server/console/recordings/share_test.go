package recordings

import (
	"context"
	"errors"
	"testing"
)

// bucket is an S3 storage kept in a folder.
type bucket struct{ *Folder }

func (bucket) Kind() string { return "s3" }

// uploaded stores a finished upload of each computer, of that many bytes.
func uploaded(t *testing.T, s *Service, sizes map[string]int) {
	t.Helper()
	for device, size := range sizes {
		r := begin(t, s, Start{DeviceID: device, DeviceName: "name of " + device, Source: "client"})
		r, err := s.AddPiece(context.Background(), r, 0, make([]byte, size), 0)
		if err == nil {
			_, err = s.Finish(context.Background(), r, StateFinished, "closed", 0)
		}
		if err != nil {
			t.Fatalf("%s: %v", device, err)
		}
	}
}

// TestAComputerKeepsToItsShareOfTheStorage: once the storage is 80 % full, a
// computer whose uploads take more than its share is answered as with a full
// storage, and the usage names it. Smaller ones and recordings of the browser
// go on, and with the size of the storage unknown all do. A computer that is
// alone has no limit.
func TestAComputerKeepsToItsShareOfTheStorage(t *testing.T) {
	three := map[string]int{"BIG": 500, "SMALL": 200, "TINY": 80}
	for _, c := range []struct {
		name  string
		sizes map[string]int // 780 bytes in all
		cap   int64
		room  int64 // on the folder's disk beyond MinFree, -1 for a disk without a size
		s3    bool
		limit bool
	}{
		{"a cap 79 % full", three, 987, 1 << 30, false, false},
		{"a cap 80 % full", three, 975, 1 << 30, false, true},
		{"a disk 79 % full", three, 0, 207, false, false},
		{"a disk 80 % full", three, 0, 195, false, true},
		{"a disk without a size", three, 0, -1, false, false},
		{"a bucket without a cap", three, 0, -1, true, false},
		{"a bucket with a cap", three, 975, -1, true, true},
		{"one computer", map[string]int{"BIG": 780}, 800, 1 << 30, false, false},
		{"two computers", map[string]int{"BIG": 700, "SMALL": 80}, 975, 1 << 30, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			each(t, func(t *testing.T, s *Service, at *clock, _ string) {
				ctx := context.Background()
				off := false
				change := SettingsChange{Encrypt: &off}
				if c.s3 {
					objects, kind, secret := bucket{&Folder{Root: t.TempDir()}}, "s3", "secret"
					s.s3Factory = func(S3Config) Storage { return objects }
					change.Storage, change.S3Secret, change.S3 = &kind, &secret, &S3Config{Endpoint: "https://s3.example.com", Region: "eu", Bucket: "rec", AccessKey: "key"}
				}
				if err := s.SaveSettings(ctx, change); err != nil {
					t.Fatal(err)
				}
				s.disk = func(string) (int64, int64, error) { return 1 << 40, 1 << 40, nil }
				uploaded(t, s, c.sizes)
				at.add(uploadGap)
				s.disk = func(string) (int64, int64, error) {
					if c.room < 0 {
						return 0, 0, nil
					}
					return MinFree + c.room, 1 << 40, nil
				}
				if err := s.SaveSettings(ctx, SettingsChange{CapBytes: &c.cap}); err != nil {
					t.Fatal(err)
				}
				u, err := s.Usage(ctx, false)
				if err != nil {
					t.Fatal(err)
				}
				if big := (Computer{"BIG", "name of BIG", 1, 500}); c.limit != (len(u.FullFor) == 1 && u.FullFor[0] == big) || !c.limit && len(u.FullFor) != 0 {
					t.Errorf("full for %v, want BIG in it: %v", u.FullFor, c.limit)
				}
				for _, in := range []Start{{DeviceID: "SMALL", Source: "client"}, {DeviceID: "BIG", Source: "browser"}, {DeviceID: "BIG", Source: "client"}} {
					var want error
					if c.limit && in.DeviceID == "BIG" {
						want = ErrStorageFull
					}
					if err := s.Ready(ctx, in.DeviceID); !errors.Is(err, want) {
						t.Errorf("%s ready: %v, want %v", in.DeviceID, err, want)
					}
					if in.Source == "browser" {
						want = nil
					}
					in.Kind, in.Format = KindClient, "webm"
					if _, err := s.Begin(ctx, in); !errors.Is(err, want) {
						t.Errorf("%s begins in the %s: %v, want %v", in.DeviceID, in.Source, err, want)
					}
				}
			})
		})
	}
}

// TestAnUploadThatRunsGoesOn: a computer past its share sends the rest of its
// upload and the next file of the session. The first one after that is
// refused, and a full storage ends the upload.
func TestAnUploadThatRunsGoesOn(t *testing.T) {
	each(t, func(t *testing.T, s *Service, at *clock, _ string) {
		ctx := context.Background()
		off, limit := false, int64(1000)
		if err := s.SaveSettings(ctx, SettingsChange{Encrypt: &off, CapBytes: &limit}); err != nil {
			t.Fatal(err)
		}
		uploaded(t, s, map[string]int{"ONE": 50, "TWO": 50})
		start := Start{DeviceID: "BIG", Source: "client"}
		r := begin(t, s, start)
		if _, err := s.AddPiece(ctx, r, 0, make([]byte, 750), 0); err != nil {
			t.Fatal(err)
		}
		at.add(2 * uploadGap)
		if err := s.Ready(ctx, "BIG"); !errors.Is(err, ErrStorageFull) {
			t.Errorf("ready for another session: %v, want %v", err, ErrStorageFull)
		}
		if _, err := s.AddPiece(ctx, r, 750, make([]byte, 50), 0); err != nil {
			t.Errorf("the next piece: %v", err)
		}
		if _, err := s.Finish(ctx, r, StateFinished, "closed", 0); err != nil {
			t.Fatal(err)
		}
		next := begin(t, s, start)
		if _, err := s.AddPiece(ctx, next, 0, make([]byte, 101), 0); !errors.Is(err, ErrStorageFull) {
			t.Errorf("a piece beyond the cap: %v, want %v", err, ErrStorageFull)
		}
		if _, err := s.Finish(ctx, next, StateFinished, "closed", 0); err != nil {
			t.Fatal(err)
		}
		at.add(uploadGap)
		if _, err := s.Begin(ctx, start); !errors.Is(err, ErrStorageFull) {
			t.Errorf("an upload after the session: %v, want %v", err, ErrStorageFull)
		}
	})
}

// TestTheShareOfAComputer: what one of so many computers may take of 1200.
func TestTheShareOfAComputer(t *testing.T) {
	for computers, want := range map[int64]int64{1: 1800, 2: 900, 3: 600, 4: 450, 6: 300, 50: 300} {
		if got := shareOf(1200, computers); got != want {
			t.Errorf("one of %d: %d, want %d", computers, got, want)
		}
	}
}
