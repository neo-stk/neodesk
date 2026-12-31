package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Root-owned files managed by SSHAccess on the VM appliance.
//
// SSHPending is where a change that lets a new key in waits until somebody
// confirms it on the VM's screen. Only root reads and writes there, so the
// account that asks (the server's) can't answer as well.
const (
	SSHPending  = "/var/lib/neodesk-appliance/ssh/request.json"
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

// ErrSSHNotWaiting is returned when the request to confirm is not the one that
// waits (any more).
var ErrSSHNotWaiting = errors.New("this SSH request is not waiting for a confirmation")

func (a SSHAccess) now() time.Time {
	if a.Now != nil {
		return a.Now().UTC()
	}
	return time.Now().UTC()
}

// allowed are the keys that may sign in now; none while SSH is off.
func (a SSHAccess) allowed() []SSHKey {
	text, err := os.ReadFile(a.Root + filepath.Join(SSHKeysDir, SSHUser))
	if err != nil {
		return nil
	}
	_, keys, _ := ParseSSHKeys(string(text))
	return keys
}

// Submit carries out r when it lets nobody new in: SSH goes off, or every key
// may sign in already. A request with a new key waits for Confirm instead, and
// SSH stays as it is until then. Either way it takes the place of a request
// that waited.
func (a SSHAccess) Submit(ctx context.Context, r SSHRequest) SSHStatus {
	_, keys, err := ParseSSHKeys(strings.Join(r.Keys, "\n"))
	now := a.allowed()
	known := map[string]bool{}
	for _, k := range now {
		known[k.Fingerprint] = true
	}
	fresh := false
	for _, k := range keys {
		fresh = fresh || !known[k.Fingerprint]
	}
	if derr := a.drop(); derr != nil {
		return SSHStatus{Enabled: len(now) > 0, User: SSHUser, Keys: now, By: r.By, At: a.now(), Error: derr.Error()}
	}
	if !r.Enabled || err != nil || !fresh {
		return a.Apply(ctx, r)
	}
	st := a.state(r.By)
	raw, err := json.Marshal(r)
	if err == nil {
		err = writeRootFile(a.Root+SSHPending, string(raw), 0o600)
	}
	if err != nil {
		st.Error = err.Error()
		return st
	}
	st.Confirm = keys
	return st
}

// state is SSH as it is, with nothing waiting.
func (a SSHAccess) state(by string) SSHStatus {
	st := SSHStatus{Keys: a.allowed(), By: by, At: a.now()}
	if len(st.Keys) > 0 {
		st.Enabled, st.User = true, SSHUser
	}
	return st
}

// Pending returns the request that waits, its keys and the ID Confirm takes;
// an error that is fs.ErrNotExist when none does.
func (a SSHAccess) Pending() (id string, keys []SSHKey, r SSHRequest, err error) {
	raw, err := os.ReadFile(a.Root + SSHPending)
	if err != nil {
		return "", nil, r, err
	}
	if err = json.Unmarshal(raw, &r); err != nil {
		return "", nil, r, err
	}
	if _, keys, err = ParseSSHKeys(strings.Join(r.Keys, "\n")); err != nil {
		return "", nil, r, err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), keys, r, nil
}

// Confirm carries out the waiting request id, the one the screen showed.
func (a SSHAccess) Confirm(ctx context.Context, id string) (SSHStatus, error) {
	waiting, _, r, err := a.Pending()
	if err != nil {
		return SSHStatus{}, err
	}
	if id != waiting {
		return SSHStatus{}, ErrSSHNotWaiting
	}
	if err := a.drop(); err != nil {
		return SSHStatus{}, err
	}
	return a.Apply(ctx, r), nil
}

// Refuse drops the waiting request; SSH stays as it is.
func (a SSHAccess) Refuse(by string) (SSHStatus, error) {
	if err := a.drop(); err != nil {
		return SSHStatus{}, err
	}
	return a.state(by), nil
}

func (a SSHAccess) drop() error {
	if err := os.Remove(a.Root + SSHPending); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("drop the waiting SSH request: %w", err)
	}
	return nil
}

// Apply carries out r and returns the resulting SSHStatus. Any failure leaves
// SSH disabled and reports the error.
func (a SSHAccess) Apply(ctx context.Context, r SSHRequest) SSHStatus {
	st := SSHStatus{By: r.By, At: a.now()}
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
