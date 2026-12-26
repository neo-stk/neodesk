package system

import (
	"os"

	"golang.org/x/sys/unix"
)

// topProcesses are the processes that use the most CPU.
func topProcesses() ([]process, error) {
	var now unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &now); err != nil {
		return nil, err
	}
	return readProcesses(os.DirFS("/proc"), float64(now.Nano())/1e9)
}
