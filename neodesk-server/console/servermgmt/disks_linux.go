package servermgmt

import (
	"context"
	"fmt"
	"os/exec"
	"time"
)

// Disks lists the mounted file systems, pseudo ones included. df also
// fails when it could not read one of them: those it read count then.
func Disks(ctx context.Context) ([]Disk, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "df", "-PTk")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	disks := parseDF(string(out))
	if err != nil && len(disks) == 0 {
		return nil, fmt.Errorf("df: %w", err)
	}
	return disks, nil
}
