package serverzone

import (
	"strings"
	"testing"
	"time"
)

func TestLocationIsUTCUntilSet(t *testing.T) {
	t.Setenv("TZ", "America/New_York")
	restore := Swap(nil)
	defer restore()
	current.Store(nil)
	if got := Location(); got != time.UTC {
		t.Fatalf("Location() = %v, want UTC", got)
	}
	if Name() != "UTC" {
		t.Fatalf("Name() = %q", Name())
	}
}

func TestLoad(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", "UTC"},
		{"  ", "UTC"},
		{"UTC", "UTC"},
		{" Europe/Berlin ", "Europe/Berlin"},
		{"Pacific/Auckland", "Pacific/Auckland"},
	} {
		loc, err := Load(tc.in)
		if err != nil || loc.String() != tc.want {
			t.Errorf("Load(%q) = %v, %v; want %s", tc.in, loc, err, tc.want)
		}
	}
	for _, bad := range []string{"Local", "Mars/Olympus", "Europe/../etc/passwd", "/etc/localtime", "+01:00"} {
		if loc, err := Load(bad); err == nil {
			t.Errorf("Load(%q) = %v, want an error", bad, loc)
		} else if !strings.Contains(err.Error(), "SERVER_TIMEZONE") {
			t.Errorf("Load(%q) error %q does not name SERVER_TIMEZONE", bad, err)
		}
	}
}
