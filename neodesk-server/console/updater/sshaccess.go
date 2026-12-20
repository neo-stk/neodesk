package updater

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Root-owned files managed by SSHAccess on the VM appliance.
const (
	SSHKeysDir  = "/etc/ssh/neodesk-authorized-keys"
	SSHSudoers  = "/etc/sudoers.d/neodesk-admin"
	sshService  = "ssh.service"
	sudoersLine = SSHUser + " ALL=(ALL:ALL) NOPASSWD: ALL\n"
)

// SSHAccess applies SSH enable/disable requests as root on the VM appliance.
type SSHAccess struct {
	Run  func(ctx context.Context, name string, args ...string) (string, error)
	Root string
	Now  func() time.Time
}

// Apply carries out r and returns the resulting SSHStatus. Any failure leaves
// SSH disabled and reports the error.
func (a SSHAccess) Apply(ctx context.Context, r SSHRequest) SSHStatus {
	now := time.Now
	if a.Now != nil {
		now = a.Now
	}
	st := SSHStatus{By: r.By, At: now().UTC()}
	if !r.Enabled {
		if err := a.off(ctx); err != nil {
			st.Error = err.Error()
		}
		return st
	}
	lines, keys, err := ParseSSHKeys(strings.Join(r.Keys, "\n"))
	if err == nil && len(keys) == 0 {
		err = fmt.Errorf("%w: at least one key is required", ErrSSHBadKey)
	}
	if err == nil {
		err = a.on(ctx, lines)
	}
	if err != nil {
		st.Error = err.Error()
		if offErr := a.off(ctx); offErr != nil {
			st.Error += "; disabling SSH failed: " + offErr.Error()
		}
		return st
	}
	st.Enabled, st.User, st.Keys = true, SSHUser, keys
	return st
}

func (a SSHAccess) on(ctx context.Context, keys []string) error {
	if _, err := a.Run(ctx, "id", "-u", SSHUser); err != nil {
		if _, err := a.Run(ctx, "useradd", "--create-home", "--user-group", "--shell", "/bin/bash", SSHUser); err != nil {
			return fmt.Errorf("create user %s: %w", SSHUser, err)
		}
	}
	if _, err := a.Run(ctx, "chage", "--expiredate", "-1", SSHUser); err != nil {
		return fmt.Errorf("unlock user %s: %w", SSHUser, err)
	}
	if err := writeRootFile(a.Root+filepath.Join(SSHKeysDir, SSHUser), strings.Join(keys, "\n")+"\n", 0o644); err != nil {
		return fmt.Errorf("write authorized keys: %w", err)
	}
	sudoers := a.Root + SSHSudoers
	if err := writeRootFile(sudoers+".new", sudoersLine, 0o440); err != nil {
		return fmt.Errorf("write sudoers rule: %w", err)
	}
	if _, err := a.Run(ctx, "visudo", "-c", "-q", "-f", sudoers+".new"); err != nil {
		_ = os.Remove(sudoers + ".new")
		return fmt.Errorf("visudo rejected rule: %w", err)
	}
	if err := os.Rename(sudoers+".new", sudoers); err != nil {
		_ = os.Remove(sudoers + ".new")
		return err
	}
	if _, err := a.Run(ctx, "systemctl", "enable", "--now", sshService); err != nil {
		return fmt.Errorf("start ssh service: %w", err)
	}
	return nil
}

func (a SSHAccess) off(ctx context.Context) error {
	var errs []error
	if _, err := a.Run(ctx, "systemctl", "disable", "--now", sshService); err != nil {
		errs = append(errs, fmt.Errorf("stop ssh service: %w", err))
	}
	for _, f := range []string{filepath.Join(SSHKeysDir, SSHUser), SSHSudoers, SSHSudoers + ".new"} {
		if err := os.Remove(a.Root + f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if _, err := a.Run(ctx, "id", "-u", SSHUser); err == nil {
		if _, err := a.Run(ctx, "chage", "--expiredate", "0", SSHUser); err != nil {
			errs = append(errs, fmt.Errorf("expire user %s: %w", SSHUser, err))
		}
		_, _ = a.Run(ctx, "loginctl", "terminate-user", SSHUser)
		_, _ = a.Run(ctx, "pkill", "-KILL", "-u", SSHUser)
	}
	return errors.Join(errs...)
}
