package filetransfer

import (
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// vectorFile is testdata/vectors.json.gz: what parseInt(size, 10) || 0 of the
// old console gave for many values.
type vectorFile struct {
	Parsed []struct {
		Value json.RawMessage `json:"value"`
		Out   *string         `json:"out"`
		Err   *string         `json:"err"`
	} `json:"parsed"`
}

func loadVectors(t testing.TB) vectorFile {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "vectors.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var file vectorFile
	if err := json.NewDecoder(zr).Decode(&file); err != nil {
		t.Fatal(err)
	}
	return file
}

// parsed is a JSON value of a vector, nil for one that is missing.
func parsed(t testing.TB, raw json.RawMessage) any {
	t.Helper()
	if raw == nil {
		return nil
	}
	value, err := goapi.Parse(raw)
	if err != nil {
		t.Fatalf("value %s of a vector: %v", raw, err)
	}
	return value
}

type quiet struct{}

func (quiet) Info(...any) {}
func (quiet) Warn(...any) {}

// TestSweepForgetsACancelledTransfer: its record goes after an hour, like
// that of a completed one.
func TestSweepForgetsACancelledTransfer(t *testing.T) {
	s, now := newService(t)
	record, err := s.CreateTransfer(Params{Filename: "a", Size: float64(5), DeviceID: "d"})
	if err != nil {
		t.Fatal(err)
	}
	s.CancelTransfer(record.ID)
	*now = now.Add(Retention)
	s.Sweep()
	if s.GetTransfer(record.ID) == nil {
		t.Fatal("the cancelled transfer is gone after exactly an hour")
	}
	*now = now.Add(time.Millisecond)
	s.Sweep()
	if s.GetTransfer(record.ID) != nil {
		t.Error("the cancelled transfer is still listed after more than an hour")
	}
}

// TestAChunkAfterTheTimeoutIsRefused: the file of a transfer that timed out
// is gone, and a late chunk must not start a new one.
func TestAChunkAfterTheTimeoutIsRefused(t *testing.T) {
	s, now := newService(t)
	record, err := s.CreateTransfer(Params{Filename: "a", Size: float64(2), DeviceID: "d"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReceiveChunk(record.ID, float64(0), "QQ=="); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(TransferTimeout + time.Millisecond)
	s.Sweep()
	if _, err := s.ReceiveChunk(record.ID, float64(1), "QQ=="); err == nil || err.Error() != "Transfer is failed" {
		t.Errorf("a chunk after the timeout: %v", err)
	}
	if _, err := os.Stat(record.TempPath); !os.IsNotExist(err) {
		t.Errorf("the late chunk made a file: %v", err)
	}
}

// TestChunkZeroStartsTheFileOver: a first chunk that is sent again replaces
// what the file holds.
func TestChunkZeroStartsTheFileOver(t *testing.T) {
	s, _ := newService(t)
	record, err := s.CreateTransfer(Params{Filename: "a", Size: float64(4), DeviceID: "d"})
	if err != nil {
		t.Fatal(err)
	}
	for _, chunk := range []string{"YWI=", "Y2Q="} { // "ab", "cd"
		if _, err := s.ReceiveChunk(record.ID, float64(0), chunk); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(record.TempPath); err != nil || string(got) != "cd" {
		t.Errorf("the file holds %q, %v; want \"cd\"", got, err)
	}
}

func TestParseSizeVectors(t *testing.T) {
	file := loadVectors(t)
	if len(file.Parsed) < 90 {
		t.Fatalf("%d sizes in the vector file, want more than 90", len(file.Parsed))
	}
	for _, v := range file.Parsed {
		size, err := ParseSize(parsed(t, v.Value))
		switch {
		case v.Err != nil:
			if err == nil || err.Error() != *v.Err {
				t.Errorf("ParseSize(%s): %v, %v; Node threw %q", v.Value, size, err, *v.Err)
			}
		case err != nil:
			t.Errorf("ParseSize(%s): error %v; Node gave %s", v.Value, err, *v.Out)
		default:
			raw, _ := httpx.Marshal(size)
			if string(raw) != *v.Out {
				t.Errorf("ParseSize(%s) = %s; Node gave %s", v.Value, raw, *v.Out)
			}
		}
	}
}
