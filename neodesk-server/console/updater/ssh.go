package updater

import (
	"crypto/rsa"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"
)

const (
	sshRequestFile = "ssh-request.json"
	sshStatusFile  = "ssh-status.json"
	// SSHUser is the single account SSH allows on the VM appliance, with sudo.
	SSHUser = "admin"
	// MaxSSHKeys caps how many authorized public keys can be configured.
	MaxSSHKeys    = 10
	maxSSHKeyLine = 16 << 10
)

var sshKeyTypes = map[string]bool{
	ssh.KeyAlgoED25519:    true,
	ssh.KeyAlgoSKED25519:  true,
	ssh.KeyAlgoRSA:        true,
	ssh.KeyAlgoECDSA256:   true,
	ssh.KeyAlgoECDSA384:   true,
	ssh.KeyAlgoECDSA521:   true,
	ssh.KeyAlgoSKECDSA256: true,
}

// ErrSSHBadKey is returned when a public key line is invalid, uses options,
// uses an unsupported algorithm, or is an RSA key under 2048 bits.
var ErrSSHBadKey = errors.New("not a valid SSH public key")

// SSHRequest is written by the console to ssh-request.json and applied by root.
type SSHRequest struct {
	Enabled bool      `json:"enabled"`
	Keys    []string  `json:"keys,omitempty"`
	By      string    `json:"by,omitempty"`
	At      time.Time `json:"at"`
}

// SSHKey describes one authorized SSH public key shown in the web console.
type SSHKey struct {
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	Comment     string `json:"comment,omitempty"`
}

// SSHStatus records the applied SSH configuration written by the root unit.
// Confirm are the keys that wait for a yes on the VM's screen.
type SSHStatus struct {
	Enabled bool      `json:"enabled"`
	User    string    `json:"user,omitempty"`
	Keys    []SSHKey  `json:"keys,omitempty"`
	Confirm []SSHKey  `json:"confirm,omitempty"`
	By      string    `json:"by,omitempty"`
	At      time.Time `json:"at"`
	Error   string    `json:"error,omitempty"`
}

// ParseSSHKeys parses authorized_keys lines, rejecting key options (from=,
// command=), unsupported key types, RSA keys smaller than 2048 bits, lines
// holding multiple keys, control characters, and lists exceeding MaxSSHKeys.
func ParseSSHKeys(text string) ([]string, []SSHKey, error) {
	var lines []string
	var keys []SSHKey
	for n, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if len(line) > maxSSHKeyLine {
			return nil, nil, fmt.Errorf("%w: line %d is too long", ErrSSHBadKey, n+1)
		}
		pub, comment, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil || len(options) > 0 || len(rest) > 0 || !sshKeyTypes[pub.Type()] {
			return nil, nil, fmt.Errorf("%w: line %d", ErrSSHBadKey, n+1)
		}
		if ck, ok := pub.(ssh.CryptoPublicKey); ok {
			if r, ok := ck.CryptoPublicKey().(*rsa.PublicKey); ok && r.N.BitLen() < 2048 {
				return nil, nil, fmt.Errorf("%w: line %d is an RSA key below 2048 bits", ErrSSHBadKey, n+1)
			}
		}
		for _, word := range strings.Fields(comment) {
			if sshKeyTypes[word] {
				return nil, nil, fmt.Errorf("%w: line %d contains more than one key", ErrSSHBadKey, n+1)
			}
		}
		comment = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, comment)
		clean := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
		if comment != "" {
			clean += " " + comment
		}
		lines = append(lines, clean)
		keys = append(keys, SSHKey{
			Type:        pub.Type(),
			Fingerprint: ssh.FingerprintSHA256(pub),
			Comment:     comment,
		})
	}
	if len(lines) > MaxSSHKeys {
		return nil, nil, fmt.Errorf("%w: more than %d keys", ErrSSHBadKey, MaxSSHKeys)
	}
	return lines, keys, nil
}

// WriteSSHRequest writes ssh-request.json for the root unit.
func WriteSSHRequest(dataDir string, r SSHRequest) error {
	if r.At.IsZero() {
		r.At = time.Now().UTC()
	}
	return writeJSONAtomic(filepath.Join(ApplianceDir(dataDir), sshRequestFile), r, 0o640)
}

// SSHRequestWaits reports whether an SSH request is pending.
func SSHRequestWaits(dataDir string) bool {
	_, err := os.Lstat(filepath.Join(ApplianceDir(dataDir), sshRequestFile))
	return err == nil
}

// TakeSSHRequest atomically reads and unlinks ssh-request.json and re-validates keys.
func TakeSSHRequest(dataDir string) (SSHRequest, error) {
	var r SSHRequest
	if err := takeRegularJSON(ApplianceDir(dataDir), sshRequestFile, maxControlJSONBytes, &r); err != nil {
		return r, err
	}
	if !r.Enabled {
		r.Keys = nil
		return r, nil
	}
	lines, _, err := ParseSSHKeys(strings.Join(r.Keys, "\n"))
	if err != nil {
		return r, err
	}
	if len(lines) == 0 {
		return r, fmt.Errorf("%w: at least one key is required", ErrSSHBadKey)
	}
	r.Keys = lines
	return r, nil
}

// WriteSSHStatus records the applied SSH status for the console.
func WriteSSHStatus(dataDir string, st SSHStatus) error {
	return writeJSONAtomic(filepath.Join(ApplianceDir(dataDir), sshStatusFile), st, 0o644)
}

// ReadSSHStatus returns the last SSH status recorded by the root unit.
func ReadSSHStatus(dataDir string) SSHStatus {
	var st SSHStatus
	if err := readRegularJSON(ApplianceDir(dataDir), sshStatusFile, maxControlJSONBytes, &st); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return SSHStatus{Error: "failed to read SSH status: " + err.Error()}
	}
	return st
}
