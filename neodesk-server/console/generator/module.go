package generator

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
)

// The module folder, DataDir/modules/neodesk-companion-generator, holds
// the console's signing seed for custom.txt. It held the templates of the
// download mode too, which is gone: those builds put a custom.txt beside
// an official client, which trusts no console's key. Branded Companions
// are built in embedded mode only, and without it computers get the
// NeoDesk Companion with its install file. A module installed before the
// rename of the app, in modules/neodesk-support-generator, is moved there
// the first time the folder is asked for.

const (
	moduleID          = "neodesk-companion-generator"
	oldModuleID       = "neodesk-support-generator"
	defaultClientRepo = companionreleases.DefaultRepo
	signingSeedName   = "custom-client-signing.seed"
)

// ModuleDir is the module's folder. The folder of a module installed
// before the rename is moved to the new name when there is none yet; one
// that can't be moved stays in use.
func (s *Service) ModuleDir() string {
	dir := filepath.Join(s.opts.DataDir, "modules", moduleID)
	if _, err := os.Lstat(dir); err == nil {
		return dir
	}
	old := filepath.Join(s.opts.DataDir, "modules", oldModuleID)
	if info, err := os.Lstat(old); err != nil || !info.IsDir() {
		return dir
	}
	moduleMoveMu.Lock()
	defer moduleMoveMu.Unlock()
	if _, err := os.Lstat(dir); err == nil {
		return dir
	}
	if err := os.Rename(old, dir); err != nil {
		return old
	}
	return dir
}

// moduleMoveMu keeps two moves of the old module folder apart.
var moduleMoveMu sync.Mutex

// EmbeddedBuildsRequired is the code of every build request without
// embedded mode, and EmbeddedBuildsRequiredMessage its text.
const (
	EmbeddedBuildsRequired        = "embedded_builds_required"
	EmbeddedBuildsRequiredMessage = "Branded Companions are built only in embedded mode (NEODESK_CLIENT_GENERATOR_MODE=embedded). " +
		"Without it, give computers the NeoDesk Companion from Install, Companion."
)

// ErrEmbeddedBuildsRequired answers a build without embedded mode.
var ErrEmbeddedBuildsRequired error = &CodedError{Code: EmbeddedBuildsRequired, Message: EmbeddedBuildsRequiredMessage}

// UnavailableStatus is GET /api/generator/module/status without embedded
// mode: nothing can be built, and why.
func UnavailableStatus() *goapi.Object {
	return goapi.NewObject(
		"status", "unavailable",
		"mode", "none",
		"ready", false,
		"builds_possible", false,
		"code", EmbeddedBuildsRequired,
		"warning", EmbeddedBuildsRequiredMessage,
	)
}

// RemoveTemplates deletes what the download mode left in the module
// folder (the templates and their state file), keeping the signing seed.
// It reports whether there was anything to delete.
func (s *Service) RemoveTemplates() (bool, error) {
	found := false
	for _, name := range []string{"templates", "state.json"} {
		path := filepath.Join(s.ModuleDir(), name)
		if _, err := os.Lstat(path); err != nil {
			continue
		}
		found = true
		if err := os.RemoveAll(path); err != nil {
			return found, err
		}
	}
	return found, nil
}

// SigningSeedPath is the file of the seed custom.txt files are signed
// with.
func (s *Service) SigningSeedPath() string { return filepath.Join(s.ModuleDir(), signingSeedName) }

var driveLetter = regexp.MustCompile(`^[a-zA-Z]:`)

var errSymlink = codeError("generator_archive_symlink")

// tmpl is `${value}` of a property: "undefined" when it is missing.
func tmpl(v any, name string) string {
	o, _ := v.(*goapi.Object)
	if o == nil || !o.Has(name) {
		return "undefined"
	}
	return jsString(o.Get(name))
}

func isFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// absPath is path.resolve(parts...).
func (s *Service) absPath(parts ...string) string {
	joined := filepath.Join(parts...)
	if !filepath.IsAbs(joined) {
		joined = filepath.Join(s.opts.WorkDir, joined)
	}
	return filepath.Clean(joined)
}

var sha256Text = regexp.MustCompile(`(?i)^[a-f0-9]{64}$`)

func (s *Service) ensureModuleDir() error {
	if err := os.MkdirAll(s.ModuleDir(), 0o777); err != nil {
		return nodeFSError(err, "mkdir", s.ModuleDir())
	}
	return nil
}

// writeFileMode is fs.writeFile with a mode: the mode counts for a new
// file only.
func writeFileMode(path string, data []byte, mode os.FileMode) error {
	if err := os.WriteFile(path, data, mode); err != nil {
		return nodeFSError(err, "open", path)
	}
	return nil
}

// SigningSeedValid reports a seed file with base64 of 32 bytes.
func (s *Service) SigningSeedValid() bool {
	raw, err := os.ReadFile(s.SigningSeedPath())
	if err != nil {
		return false
	}
	value := jsTrim(decodeUTF8(raw))
	return strictBase64.MatchString(value) && len(nodeBase64Decode(value)) == 32
}

var strictBase64 = regexp.MustCompile(`^[A-Za-z0-9+/]+={0,2}$`)

// errorMessage is err.message || String(err).
func errorMessage(err error) string {
	return err.Error()
}

// CodedError is an error with err.code set, which the routes answer
// differently.
type CodedError struct {
	Code    string
	Message string
	// StatusCode is the HTTP status of a failed GitHub request.
	StatusCode int
	Details    []string
}

func (e *CodedError) Error() string { return e.Message }

// ErrorCode is err.code: the Code of a CodedError, "" otherwise.
func ErrorCode(err error) string {
	var c *CodedError
	if errors.As(err, &c) {
		return c.Code
	}
	return ""
}

// StatusCodeOf is err.statusCode.
func StatusCodeOf(err error) int {
	var c *CodedError
	if errors.As(err, &c) {
		return c.StatusCode
	}
	return 0
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", nodeFSError(err, "open", path)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func hasDotDot(entry string) bool {
	for _, part := range strings.Split(entry, "/") {
		if part == ".." {
			return true
		}
	}
	return false
}

// CopySigningSeedIfPresent takes the signing seed from
// NEODESK_CUSTOM_CLIENT_SIGNING_SEED, else from the first of these
// files that exists: DataDir, ConsoleDir, ../res/neodesk next to
// ConsoleDir and the working directory, each custom-client-signing.seed.
// It writes it into the module and reports whether it found one; a seed
// that is not base64 of 32 bytes is an error.
func (s *Service) CopySigningSeedIfPresent() (bool, error) {
	if err := s.ensureModuleDir(); err != nil {
		return false, err
	}
	write := func(value string) (bool, error) {
		if !strictBase64.MatchString(value) || len(nodeBase64Decode(value)) != 32 {
			return false, ErrSigningSeedInvalid
		}
		if err := writeFileMode(s.SigningSeedPath(), []byte(value+"\n"), 0o600); err != nil {
			return false, err
		}
		return true, nil
	}
	if fromEnv := jsTrim(s.getenv("NEODESK_CUSTOM_CLIENT_SIGNING_SEED")); fromEnv != "" {
		return write(removeJSSpace(fromEnv))
	}
	candidates := []string{
		filepath.Join(s.opts.DataDir, signingSeedName),
		filepath.Join(s.opts.ConsoleDir, signingSeedName),
		filepath.Join(s.opts.ConsoleDir, "..", "res", "neodesk", signingSeedName),
		filepath.Join(s.opts.WorkDir, signingSeedName),
	}
	for _, src := range candidates {
		if !exists(src) {
			continue
		}
		raw, err := os.ReadFile(src)
		if err != nil {
			return false, nodeFSError(err, "open", src)
		}
		return write(removeJSSpace(decodeUTF8(raw)))
	}
	return false, nil
}

// removeJSSpace is text.replace(/\s+/g, ”).
func removeJSSpace(text string) string {
	return strings.Map(func(r rune) rune {
		if isJSSpace(r) {
			return -1
		}
		return r
	}, text)
}

// SigningSeed is the seed custom.txt files are signed with: the module's
// seed file, else NEODESK_CUSTOM_CLIENT_SIGNING_SEED.
func (s *Service) SigningSeed() string {
	if raw, err := os.ReadFile(s.SigningSeedPath()); err == nil {
		return jsTrim(decodeUTF8(raw))
	} else if exists(s.SigningSeedPath()) {
		return ""
	}
	return jsTrim(s.getenv("NEODESK_CUSTOM_CLIENT_SIGNING_SEED"))
}
