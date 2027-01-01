package onboard

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
)

// The kinds of session a device without a desktop opens under its shell's
// rules (A281 to A284).
const (
	ShellTerminal = "terminal"
	ShellFiles    = "files"
)

// shellKinds are those kinds with the permission and the client feature
// each needs. Files act with the shell account's rights (A283), so they
// need the shell's permission.
var shellKinds = map[string]struct{ permission, feature string }{
	ShellTerminal: {auth.PermDeviceShell, "terminal"},
	ShellFiles:    {auth.PermDeviceShell, "file_transfer"},
}

// IsShellKind reports whether kind is one of them.
func IsShellKind(kind string) bool {
	_, known := shellKinds[kind]
	return known
}

// ShellCaller is the account that opens such a session.
type ShellCaller struct {
	ID       int64
	Username string
	Role     string
	Disabled bool
}

// ShellRules decides who opens a terminal or the files of a device under
// its shell's rules. The device's question (POST /api/nd/shell/caller) and
// the browser's bridge (/ws/rendezvous) both ask Refusal.
type ShellRules struct {
	Permission  func(ctx context.Context, role, permission string) (bool, error)
	Device      func(ctx context.Context, id string) *goapi.Object
	CanAccess   func(ctx context.Context, user *session.User, device *goapi.Object) (bool, error)
	FeaturesOff func(ctx context.Context, userID int64) ([]string, error)
}

// Refusal is why the server doesn't let the caller open kind on the
// device, "" when it does. The reasons and their order are the table in
// console/routes/onboard/PROTOCOL.md, "Shell and file callers". A device
// the server has no shell facts of counts as one with a desktop.
func (r ShellRules) Refusal(ctx context.Context, kind, deviceID string, caller ShellCaller, pair *UnattendedPair) (string, error) {
	need, known := shellKinds[kind]
	if !known || pair == nil || pair.Shell == nil {
		return "no_permission", nil
	}
	shell := pair.Shell
	switch {
	case !shell.Headless && !shell.SignedOut:
		return "not_headless", nil
	case shell.Login == "device_password":
		return "password_login", nil
	case shell.SignedOut && !shell.SignedOutAllowed:
		return "signed_out_off", nil
	case kind == ShellTerminal && !shell.Allowed:
		return "shell_off", nil
	case kind == ShellFiles && !shell.FilesAllowed:
		return "files_off", nil
	case caller.Disabled || r.Permission == nil || r.Device == nil || r.CanAccess == nil || r.FeaturesOff == nil:
		return "no_permission", nil
	}
	may, err := r.Permission(ctx, caller.Role, need.permission)
	if err != nil {
		return "", fmt.Errorf("permission: %w", err)
	}
	if !may {
		return "no_permission", nil
	}
	user := &session.User{ID: caller.ID, Username: caller.Username, Role: caller.Role}
	inScope, err := r.CanAccess(ctx, user, r.Device(ctx, deviceID))
	if err != nil {
		return "", fmt.Errorf("scope: %w", err)
	}
	if !inScope {
		return "no_permission", nil
	}
	off, err := r.FeaturesOff(ctx, caller.ID)
	if err != nil {
		return "", fmt.Errorf("client features: %w", err)
	}
	switch {
	case slices.Contains(off, need.feature):
		return "feature_off", nil
	case !operatorAllowed(pair, caller.Username):
		return "operator_not_allowed", nil
	case shell.User == "":
		return "no_shell_user", nil
	case shell.SignedOut && shell.User == "root" && !shell.RootAllowed:
		return "root_not_allowed", nil
	}
	return "", nil
}

// operatorAllowed applies the organization's and the device's allowed
// operators: the username, trimmed, must be in each list that has names.
func operatorAllowed(pair *UnattendedPair, username string) bool {
	username = strings.TrimSpace(username)
	in := func(list []string) bool {
		if len(list) == 0 {
			return true
		}
		for _, name := range list {
			if strings.TrimSpace(name) == username {
				return true
			}
		}
		return false
	}
	if !in(pair.OrgOperators) {
		return false
	}
	return pair.Access == nil || in(pair.Access.AllowedOperators)
}

// ShellDevice asks the API server for a device's inputs of these rules
// before a session to it exists. The answer names no account, and SignedOut
// is the last word of a managed Mac's service, if that is recent: the Mac
// proves it once the session opens.
func (s *Sessions) ShellDevice(ctx context.Context, deviceID string) (*UnattendedPair, error) {
	resp, err := s.api.Request(ctx, http.MethodPost, "/shell/device", goapi.Body(map[string]string{"device_id": deviceID}),
		goapi.ValidateStatus(func(int) bool { return true }))
	if err != nil {
		return nil, fmt.Errorf("POST /shell/device: %w", err)
	}
	if resp.Status != http.StatusOK {
		return nil, fmt.Errorf("POST /shell/device: the API server answered %d", resp.Status)
	}
	var pair UnattendedPair
	if err := resp.Decode(&pair); err != nil {
		return nil, fmt.Errorf("POST /shell/device: %w", err)
	}
	return &pair, nil
}
