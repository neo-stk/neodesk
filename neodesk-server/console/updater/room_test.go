package updater

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

// sizedBackup is a data backup that holds size bytes.
type sizedBackup struct {
	size int64
	made int
}

func (b *sizedBackup) FullBackupSize(context.Context) int64 { return b.size }

func (b *sizedBackup) CreateFullBackup(context.Context) ([]byte, string, error) {
	b.made++
	return []byte("archive"), "neodesk-backup-2026-11-18-12-00-00.tar.gz", nil
}

// An update counts its backup by the full size. When only the backup may
// not fit, the operator may try it anyway or leave it out; when the
// binaries don't fit, nothing lets it through.
func TestUpdateCountsTheBackup(t *testing.T) {
	const gb = int64(1) << 30
	free := 10 * gb
	data := &sizedBackup{size: 6 * gb}
	in := newInstall(t, func(o *Options) {
		o.FreeSpace = func(string) (int64, error) { return free, nil }
		o.DataBackup = data
	})
	in.gh.serve(newTestRelease("3.6.0", newCommit, BranchStable))
	ctx := context.Background()
	before, err := os.ReadFile(in.binary)
	if err != nil {
		t.Fatal(err)
	}

	pf := in.svc.Preflight(ctx, newCommit)
	if !pf.Ready || pf.BackupDisk == nil || !pf.BackupDisk.short() || pf.BackupDisk.MinimumFreeBytes < 2*data.size+roomReserve || pf.Disk.short() {
		t.Fatalf("preflight: ready %v, disk %+v, backup %+v", pf.Ready, pf.Disk, pf.BackupDisk)
	}
	var noRoom *ErrNoRoomForBackup
	if _, err := in.svc.Install(ctx, InstallOptions{SHA: newCommit, Backup: true}); !errors.As(err, &noRoom) {
		t.Fatalf("install with too little room: %v", err)
	}

	free = 10 << 20
	for _, o := range []InstallOptions{{SHA: newCommit, Backup: true, SkipRoomCheck: true}, {SHA: newCommit}} {
		if _, err := in.svc.Install(ctx, o); err == nil || !strings.Contains(err.Error(), "Insufficient free disk space") {
			t.Fatalf("the binaries don't fit, %+v: %v", o, err)
		}
	}
	if now, _ := os.ReadFile(in.binary); string(now) != string(before) || data.made != 0 {
		t.Fatalf("a refused install changed something: %d backups", data.made)
	}

	free = 10 * gb
	if _, err := in.svc.Install(ctx, InstallOptions{SHA: newCommit, Backup: true, SkipRoomCheck: true}); err != nil || data.made != 1 {
		t.Fatalf("tried anyway: %v, %d backups", err, data.made)
	}
}

func TestUpdateWithRoomForItsBackup(t *testing.T) {
	in := newInstall(t, func(o *Options) { o.DataBackup = &sizedBackup{size: 1 << 30} })
	in.gh.serve(newTestRelease("3.6.0", newCommit, BranchStable))
	if pf := in.svc.Preflight(context.Background(), newCommit); !pf.Ready || pf.BackupDisk == nil || pf.BackupDisk.short() {
		t.Fatalf("%+v", pf.BackupDisk)
	}
	if _, err := in.svc.Install(context.Background(), InstallOptions{SHA: newCommit, Backup: true}); err != nil {
		t.Fatal(err)
	}
}
