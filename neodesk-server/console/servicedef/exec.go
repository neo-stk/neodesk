package servicedef

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/advancedconfig"
)

// commandTimeout is how long one command may take.
const commandTimeout = 5 * time.Second

// RunShell runs a command line with the system's shell (/bin/sh -c, on
// Windows cmd.exe /d /s /c) and returns its standard output. Its errors
// read like those of Node's execSync: "Command failed: " with the
// command and what it wrote to standard error, or "spawnSync /bin/sh
// ETIMEDOUT" after five seconds.
func RunShell(ctx context.Context, command string) (string, error) {
	shell, args := "/bin/sh", []string{"-c", command}
	if runtime.GOOS == "windows" {
		shell = os.Getenv("ComSpec")
		if shell == "" {
			shell = "cmd.exe"
		}
		args = []string{"/d", "/s", "/c", command}
	}
	out, err := run(ctx, shell, args, command)
	return out, err
}

// RunFile runs a program without a shell, with the errors of Node's
// execFileSync.
func RunFile(ctx context.Context, name string, args ...string) error {
	_, err := run(ctx, name, args, strings.Join(append([]string{name}, args...), " "))
	return err
}

func run(ctx context.Context, name string, args []string, shown string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return advancedconfig.DecodeUTF8(stdout.Bytes()), nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", errors.New("spawnSync " + name + " ETIMEDOUT")
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		message := "Command failed: " + shown
		if stderr.Len() > 0 {
			message += "\n" + advancedconfig.DecodeUTF8(stderr.Bytes())
		}
		return "", errors.New(message)
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return "", errors.New("spawnSync " + name + " ENOENT")
	}
	return "", err
}
