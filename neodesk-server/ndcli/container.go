package ndcli

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// In the NeoDesk image NEODESK_CLI_VOLUME names root's config folder,
// which the compose files mount as a volume of its own (neodesk-cli): a
// sign-in saved anywhere else in the container is gone when the container
// is made new, as at every update.
const containerVolumeEnv = "NEODESK_CLI_VOLUME"

// noteContainerSignIn tells, after login saved path in the NeoDesk image,
// when the sign-in is lost with the container and what to do instead: sign
// in as root, or get the compose file with the volume.
func noteContainerSignIn(env *Env, path string) {
	volume := env.Getenv(containerVolumeEnv)
	if volume == "" || env.MountPoints == nil {
		return
	}
	mounts, err := env.MountPoints()
	if err != nil || onVolume(path, mounts) {
		return
	}
	if within(path, volume) {
		fmt.Fprintf(env.Stderr, "neodesk: %s is no volume in this container, so this sign-in is lost when the container is made new, as at every update. The compose file of this release mounts the volume neodesk-cli there: update with neodesk-docker.sh update, or add that volume to your compose file.\n", volume)
		return
	}
	fmt.Fprintf(env.Stderr, "neodesk: %s is inside the container, so this sign-in is lost when the container is made new, as at every update. Sign in as root instead (docker exec without --user): root's sign-in is kept in the volume neodesk-cli at %s.\n", path, volume)
}

// onVolume reports whether path is below a mount point other than the
// container's own file system and the kernel's (/proc, /sys, /dev).
func onVolume(path string, mounts []string) bool {
	for _, m := range mounts {
		m = filepath.Clean(m)
		if m == "/" || within(m, "/proc") || within(m, "/sys") || within(m, "/dev") {
			continue
		}
		if within(path, m) {
			return true
		}
	}
	return false
}

// within reports whether path is dir or below it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// mountPoints lists the process's mount points from /proc/self/mountinfo
// (Linux), where the fifth field is the mount point with spaces and the
// like written as octal escapes.
func mountPoints() ([]string, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 64*1024), 1024*1024)
	for s.Scan() {
		fields := strings.Fields(s.Text())
		if len(fields) < 5 {
			continue
		}
		out = append(out, unescapeMount(fields[4]))
	}
	return out, s.Err()
}

// unescapeMount turns mountinfo's \040, \011, \012 and \134 back into
// the characters.
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if c, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(c))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
