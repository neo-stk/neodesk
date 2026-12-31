package updater

import (
	"context"
	"os"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
)

// The free space an update from the browser needs, by the rule the
// installers have (room_for_update in install/neodesk.sh): the new binary
// and the copy of the running one, twice what the data backup holds (a
// copy of the database, then the archive), and a reserve on top. The
// backup counts with its full size, for it may not pack well; most pack to
// a fraction, so the operator may try it anyway. The binaries and the
// reserve always count.

// roomReserve stays free beside the files of an update: the first start
// with a new binary changes the database, and the logs go on.
const roomReserve int64 = 100 << 20

// BackupSizer says how many bytes a data backup holds before it is packed.
// A DataBackup may have it; without it the backup doesn't count.
type BackupSizer interface {
	FullBackupSize(ctx context.Context) int64
}

// ErrNoRoomForBackup is the refusal of an install whose backup may not fit
// (InstallOptions.SkipRoomCheck).
type ErrNoRoomForBackup struct{ Disk Disk }

func (e *ErrNoRoomForBackup) Error() string {
	return "The backup before the update may not fit: " + shortOf(e.Disk) +
		". Free some space there, or install without the check (skip_room_check)"
}

func shortOf(d Disk) string {
	system := humanize.System(time.UTC)
	return "up to " + system.Bytes(d.MinimumFreeBytes) + " are needed under " + d.Path + " and " +
		system.Bytes(*d.AvailableBytes) + " are free"
}

// room is the free space at the data folder and, when the binary is on
// another disk, at the binary's folder, for the binaries; and at the data
// folder with the backup too, nil when there is nothing to count. size is
// the size of the new binary, 0 when it isn't known.
func (s *Service) room(ctx context.Context, paths *BinaryPaths, size int64) (data Disk, binary, backup *Disk) {
	var running int64
	if paths != nil {
		if info, err := os.Stat(paths.Binary); err == nil {
			running = info.Size()
		}
	}
	// The download and the copy of the running binary are in the data
	// folder, the new binary beside the one it replaces
	files := size + running
	if paths != nil && paths.Dir != s.opts.DataDir {
		if sameDisk(paths.Dir, s.opts.DataDir) {
			files += size
		}
		d := s.disk(paths.Dir, size)
		binary = &d
	}
	data = s.disk(s.opts.DataDir, files)
	if sizer, ok := s.opts.DataBackup.(BackupSizer); ok {
		if bytes := sizer.FullBackupSize(ctx); bytes > 0 {
			d := s.disk(s.opts.DataDir, files+2*bytes)
			backup = &d
		}
	}
	return data, binary, backup
}

// checkRoom refuses an install that has too little space, before it writes
// anything. Space nobody can tell stops nothing.
func (s *Service) checkRoom(ctx context.Context, rel *Release, o InstallOptions) error {
	paths, err := ResolveBinaryPaths(s.opts.Executable)
	if err != nil {
		return err
	}
	var size int64
	if rel.Asset != nil {
		size = rel.Asset.Size
	}
	data, binary, backup := s.room(ctx, &paths, size)
	for _, d := range []*Disk{&data, binary} {
		if d != nil && d.short() {
			return &RequestError{Status: 409, Message: diskText(*d)}
		}
	}
	if o.Backup && !o.SkipRoomCheck && backup != nil && backup.short() {
		return &ErrNoRoomForBackup{Disk: *backup}
	}
	return nil
}
