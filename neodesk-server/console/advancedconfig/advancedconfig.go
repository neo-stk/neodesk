// Package advancedconfig is the configuration file editor of the settings
// page: a fixed list of the server's and the console's configuration
// files that an operator with server.config can read and overwrite
// (services/advancedConfigService.js of the old console).
//
// A caller names a file by its id, never by a path. The paths are worked
// out on every call from the options and two environment variables, as
// the old console did:
//
//	console-env              <console>/.env
//	console-env-local        <console>/.env.local                      may be created
//	console-session-secret   <data>/.session_secret                    may be created
//	go-blocklist             BLOCKLIST_FILE, else <keys>/blocklist.txt may be created
//	go-audit-log             AUDIT_LOG_FILE when absolute, else the    may be created
//	                         first of /var/log/neodesk/audit.jsonl
//	                         and <keys>/audit.jsonl that exists, else
//	                         /var/log/neodesk/audit.jsonl. On Windows
//	                         <keys>/audit.jsonl
//	systemd-console          /etc/systemd/system/neodesk-console.service   Linux only
//	systemd-server           /etc/systemd/system/neodesk-server.service    Linux only
//	build-env                NEODESK_BUILD_ENV_FILE, else           may be created, Linux only
//	                         /etc/neodesk/build.env
//	docker-supervisord       <console>/../docker/supervisord.conf
//	docker-compose           <console>/../docker-compose.yml
//
// The entries marked secret hold the server's secrets: the env files
// (SESSION_SECRET, PANEL_TRUST_SECRET, the vault keys, the GitHub tokens,
// the database address), the session secret, and the build settings
// (NEODESK_GITHUB_TOKEN, NEODESK_CUSTOM_CLIENT_SIGNING_SEED). Only a super
// admin reads or writes them (HoldsSecrets). The units, supervisord's and
// Docker Compose's file say which programs the host runs: only a super
// admin reads them, and they are changed on the host.
//
// Files are read and written up to 512 KiB. A write of a file that exists
// first copies it to "<path>.bak.<time>", and RestoreBackup copies such a
// backup back; the managedconfig.KeptBackups newest backups of a file
// stay. These files hold secrets: nothing here logs their content.
package advancedconfig

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/managedconfig"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/fixedpath"
)

// MaxBytes is the largest file the editor reads or writes.
const MaxBytes = 512_000

// The refusals of the editor. Their texts are the messages the old
// console threw; the settings routes turn them into translated answers.
var (
	ErrUnknownFile    = errors.New("unknown_file")
	ErrNotFound       = errors.New("not_found")
	ErrNotAFile       = errors.New("not_a_file")
	ErrTooLarge       = errors.New("file_too_large")
	ErrBinary         = errors.New("binary_file")
	ErrInvalidContent = errors.New("invalid_content")
	ErrNotWritable    = errors.New("not_writable")
	ErrInvalidBackup  = errors.New("invalid_backup")
	ErrWeakSecret     = errors.New("weak_secret")
	ErrHostOnlyKey    = errors.New("host_only_key")
	ErrReadOnly       = errors.New("read_only")
	ErrHostOnlyFile   = errors.New("host_only_file")
)

// Options are the settings of a Service.
type Options struct {
	// ConsoleDir is the old console's folder (CONSOLE_DIR; the folder of
	// web-nodejs): its .env and .env.local, and through its parent the
	// repository's docker files.
	ConsoleDir string
	// DataDir is the console's data folder (DATA_DIR): .session_secret.
	DataDir string
	// KeysPath is the server's keys folder (KEYS_PATH, RUSTDESK_DIR,
	// RUSTDESK_PATH): blocklist.txt and audit.jsonl.
	KeysPath string
	// Getenv reads AUDIT_LOG_FILE and NEODESK_BUILD_ENV_FILE on every
	// call. Nil reads nothing.
	Getenv func(string) string
	// Platform is the operating system as Node names it
	// (process.platform): "linux" lists the systemd units and the build
	// settings. Empty means the running system.
	Platform string
	// Now is the clock of the backup names. Nil means time.Now.
	Now func() time.Time
}

// Service reads and writes the files of the catalog. It is safe for
// concurrent use; one write or restore runs at a time.
type Service struct {
	// noContentChecks gives the editor the old console's rules: it lets a
	// write through that the checks of L399, L404 and L410 refuse. The
	// replay of the old console's vectors, which saved such content and
	// wrote the audit log, turns it on to check the rest of their steps.
	noContentChecks bool
	opts            Options
	// writable is fs.access(path, W_OK); tests replace it, because a test
	// that runs as root may write everything.
	writable func(path string) bool
	mu       sync.Mutex
}

// New returns a Service.
func New(opts Options) *Service {
	if opts.Getenv == nil {
		opts.Getenv = func(string) string { return "" }
	}
	if opts.Platform == "" {
		opts.Platform = runtime.GOOS
		if opts.Platform == "windows" {
			opts.Platform = "win32"
		}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Service{opts: opts, writable: writable}
}

// definition is an entry of the catalog.
type definition struct {
	id              string
	path            func(s *Service) string
	category        string
	requiresRestart string
	canCreate       bool
	linuxOnly       bool
	// readOnly is a file the editor shows but never writes: the server's
	// audit log, which a web admin could otherwise rewrite (L404).
	readOnly bool
	// hostOnly is a file that says which programs the host runs, and as
	// whom: a service unit, supervisord's and Docker Compose's file. The
	// console shows it to super admins, as it can hold secrets too, and
	// never writes it, like the keys in managedconfig.HostOnlyKeys. A
	// backup of an earlier version's save still goes back (RestoreBackup).
	hostOnly bool
	// secret is a file that holds the server's secrets, the kind a full
	// backup counts as secret (backup.PartEnv, backup.PartSessionSecret)
	// and the build's token and signing seed
	secret bool
}

// catalog is the fixed list of files, in the order the editor lists them.
var catalog = []definition{
	{id: "console-env", category: "console", requiresRestart: "console", secret: true,
		path: func(s *Service) string { return filepath.Join(s.opts.ConsoleDir, ".env") }},
	{id: "console-env-local", category: "console", requiresRestart: "console", canCreate: true, secret: true,
		path: func(s *Service) string { return filepath.Join(s.opts.ConsoleDir, ".env.local") }},
	{id: "console-session-secret", category: "console", requiresRestart: "console", canCreate: true, secret: true,
		path: func(s *Service) string { return filepath.Join(s.opts.DataDir, ".session_secret") }},
	{id: "go-blocklist", category: "goserver", requiresRestart: "goserver", canCreate: true,
		path: (*Service).blocklistPath},
	{id: "go-audit-log", category: "goserver", requiresRestart: "goserver", canCreate: true, readOnly: true,
		path: (*Service).auditLogPath},
	{id: "systemd-console", category: "system", requiresRestart: "systemd", linuxOnly: true, hostOnly: true,
		path: func(*Service) string { return "/etc/systemd/system/neodesk-console.service" }},
	{id: "systemd-server", category: "system", requiresRestart: "systemd", linuxOnly: true, hostOnly: true,
		path: func(*Service) string { return "/etc/systemd/system/neodesk-server.service" }},
	{id: "build-env", category: "system", requiresRestart: "none", canCreate: true, linuxOnly: true, secret: true,
		path: func(s *Service) string {
			if p := s.opts.Getenv("NEODESK_BUILD_ENV_FILE"); p != "" {
				return p
			}
			return "/etc/neodesk/build.env"
		}},
	{id: "docker-supervisord", category: "console", requiresRestart: "console", hostOnly: true,
		path: func(s *Service) string { return filepath.Join(s.opts.ConsoleDir, "..", "docker", "supervisord.conf") }},
	{id: "docker-compose", category: "console", requiresRestart: "console", hostOnly: true,
		path: func(s *Service) string { return filepath.Join(s.opts.ConsoleDir, "..", "docker-compose.yml") }},
}

// changesHostOnlyKeys reports whether saving text over the env file at
// path would add, change or remove a key that is set on the host only
// (managedconfig.HostOnlyKeys). A file that cannot be read counts as
// empty.
func changesHostOnlyKeys(path, text string) bool {
	old, _ := os.ReadFile(resolve(path))
	before, after := managedconfig.HostOnlyValues(string(old)), managedconfig.HostOnlyValues(text)
	if len(before) != len(after) {
		return true
	}
	for key, value := range before {
		if got, ok := after[key]; !ok || got != value {
			return true
		}
	}
	return false
}

// buildEnvLine is a line of the build settings file as the client
// generator reads it (generator.loadBuildEnvironment, the same pattern):
// white space, a name, white space around "=", the value without white
// space around it. It takes more than envLine does (white space before
// "=", a name that starts with "_"), so the editor checks that file by
// the generator's own rule.
var buildEnvLine = regexp.MustCompile(`^[\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]*([A-Z_][A-Z0-9_]*)[\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]*=[\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]*(.*?)[\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]*$`)

var lineBreak = regexp.MustCompile(`\r?\n`)

// buildHostOnlyValues are the values the generator takes from a build
// settings file for the host-only keys: the first line of a key wins.
func buildHostOnlyValues(text string) map[string]string {
	values := map[string]string{}
	for _, line := range lineBreak.Split(text, -1) {
		m := buildEnvLine.FindStringSubmatch(line)
		if m == nil || !managedconfig.HostOnlyKeys[m[1]] {
			continue
		}
		if _, seen := values[m[1]]; !seen {
			values[m[1]] = m[2]
		}
	}
	return values
}

// changesBuildHostOnlyKeys is changesHostOnlyKeys for the build settings
// file, read the way the client generator reads it. The generator takes
// NEODESK_CLIENT_BUILD_COMMAND, the signing seed and the GitHub token from
// that file, and those are set on the host only (L410).
func changesBuildHostOnlyKeys(path, text string) bool {
	old, _ := os.ReadFile(resolve(path))
	before, after := buildHostOnlyValues(string(old)), buildHostOnlyValues(text)
	if len(before) != len(after) {
		return true
	}
	for key, value := range before {
		if got, ok := after[key]; !ok || got != value {
			return true
		}
	}
	return false
}

// MinSecretLength is the shortest session secret the editor saves.
const MinSecretLength = 32

// strongSecret reports whether text, without the white space around it,
// is a session secret the editor saves: at least MinSecretLength
// characters and no white space or control character inside.
func strongSecret(text string) bool {
	secret := strings.TrimSpace(text)
	if utf8.RuneCountInString(secret) < MinSecretLength {
		return false
	}
	for _, r := range secret {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// blocklistPath is the file the server loads its blocklist from:
// BLOCKLIST_FILE when it is set, else blocklist.txt in the key folder, as
// the server finds it (L403).
func (s *Service) blocklistPath() string {
	if p := strings.TrimSpace(s.opts.Getenv("BLOCKLIST_FILE")); p != "" {
		return p
	}
	return filepath.Join(s.opts.KeysPath, "blocklist.txt")
}

const defaultAuditLog = "/var/log/neodesk/audit.jsonl"

// auditLogPath is AUDIT_LOG_FILE when it is absolute, else the first of
// the usual places that exists, else the first usual place. On Windows
// that is the keys folder alone.
func (s *Service) auditLogPath() string {
	if p := s.opts.Getenv("AUDIT_LOG_FILE"); p != "" && isAbsolute(p) {
		return p
	}
	keysLog := filepath.Join(s.opts.KeysPath, "audit.jsonl")
	if s.opts.Platform == "win32" || !exists(defaultAuditLog) && exists(keysLog) {
		return keysLog
	}
	return defaultAuditLog
}

// isAbsolute is Node's path.isAbsolute.
func isAbsolute(p string) bool {
	if runtime.GOOS == "windows" {
		return filepath.IsAbs(p) || strings.HasPrefix(p, `\`) || strings.HasPrefix(p, "/")
	}
	return strings.HasPrefix(p, "/")
}

// exists is fs.existsSync.
func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// lookup finds the catalog entry of an id that is allowed on this
// platform: getDefinition and isPlatformAllowed.
// RequiresRestart names what has to restart before a change of the file
// with id takes effect ("console", "goserver", "systemd" or "none"). ok
// is false for an id the editor does not offer here.
func (s *Service) RequiresRestart(id string) (string, bool) {
	def, ok := s.lookup(id)
	return def.requiresRestart, ok
}

// HoldsSecrets reports whether the file with id holds the server's
// secrets or can hold some, as the files the host runs programs by, so
// that only a super admin may read or write it. It is false for an id the
// editor does not offer here.
func (s *Service) HoldsSecrets(id string) bool {
	def, ok := s.lookup(id)
	return ok && (def.secret || def.hostOnly && !s.noContentChecks)
}

func (s *Service) lookup(id any) (definition, bool) {
	text, ok := id.(string)
	if !ok || text == "" {
		return definition{}, false
	}
	for _, def := range catalog {
		if def.id == text {
			return def, s.allowed(def)
		}
	}
	return definition{}, false
}

func (s *Service) allowed(def definition) bool {
	return !def.linuxOnly || s.opts.Platform == "linux"
}

// File is an entry of the list: the catalog's facts and what the file
// system says about the file. Mtime is null for a file that is not there.
type File struct {
	ID              string  `json:"id"`
	Path            string  `json:"path"`
	Category        string  `json:"category"`
	RequiresRestart string  `json:"requires_restart"`
	CanCreate       bool    `json:"can_create"`
	Exists          bool    `json:"exists"`
	Size            int64   `json:"size_bytes"`
	Mtime           *string `json:"mtime"`
	Readable        bool    `json:"readable"`
	Writable        bool    `json:"writable"`
	// Error is the message of a failed look at the file, other than "not
	// there".
	Error string `json:"error,omitempty"`
}

// fileState is statEntry: whether the file is there, and whether it can
// be read and written.
type fileState struct {
	exists, readable, writable bool
	size                       int64
	mtime                      *string
	err                        string
}

func (s *Service) state(def definition, path string) fileState {
	readOnly := (def.readOnly || def.hostOnly) && !s.noContentChecks
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// A file saving creates only where its folder can be made
			// and written (L404)
			return fileState{writable: def.canCreate && !readOnly && (s.noContentChecks || s.canMake(path))}
		}
		return fileState{err: nodeError(err, "stat", path).Error()}
	}
	mtime := mtimeOf(info)
	return fileState{
		exists: true, readable: true, writable: !readOnly && s.canWrite(path, info),
		size: info.Size(), mtime: &mtime,
	}
}

// canMake reports whether a file that is not there can be made: the
// nearest folder of the path that is there is a folder this process may
// write.
func (s *Service) canMake(path string) bool {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err == nil {
			return info.IsDir() && s.writable(dir)
		}
		if !errors.Is(err, fs.ErrNotExist) || filepath.Dir(dir) == dir {
			return false
		}
	}
}

// canWrite reports whether the file can be written, or, for something
// that is not a regular file, whether its folder can.
func (s *Service) canWrite(path string, info fs.FileInfo) bool {
	if s.writable(path) {
		return true
	}
	if info.Mode().IsRegular() {
		return false
	}
	return s.writable(filepath.Dir(path))
}

// ListFiles lists the catalog's files for this platform.
func (s *Service) ListFiles() []File {
	files := []File{}
	for _, def := range catalog {
		if !s.allowed(def) {
			continue
		}
		path := def.path(s)
		st := s.state(def, path)
		files = append(files, File{
			ID: def.id, Path: path, Category: def.category, RequiresRestart: def.requiresRestart,
			CanCreate: def.canCreate && (!def.readOnly || s.noContentChecks), Exists: st.exists, Size: st.size, Mtime: st.mtime,
			Readable: st.readable, Writable: st.writable, Error: st.err,
		})
	}
	return files
}

// Content is a file as the editor shows it.
type Content struct {
	ID              string `json:"id"`
	Path            string `json:"path"`
	Size            int64  `json:"size_bytes"`
	Mtime           string `json:"mtime"`
	RequiresRestart string `json:"requires_restart"`
	Content         Text   `json:"content"`
}

// ReadFile reads a file of the catalog.
//
// Errors: ErrUnknownFile, ErrNotFound, ErrNotAFile (a folder),
// ErrTooLarge (over MaxBytes), ErrBinary (a NUL byte), and the file
// system's own errors.
func (s *Service) ReadFile(id string) (*Content, error) {
	def, ok := s.lookup(id)
	if !ok {
		return nil, ErrUnknownFile
	}
	path := resolve(def.path(s))
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, nodeError(err, "stat", path)
	}
	if !info.Mode().IsRegular() {
		return nil, ErrNotAFile
	}
	if info.Size() > MaxBytes {
		return nil, ErrTooLarge
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nodeError(err, "open", path)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, ErrBinary
	}
	return &Content{
		ID: def.id, Path: path, Size: info.Size(), Mtime: mtimeOf(info),
		RequiresRestart: def.requiresRestart, Content: Text(DecodeUTF8(data)),
	}, nil
}

// Written is what a write did. BackupPath is null when there was nothing
// to back up or the backup failed.
type Written struct {
	ID              string  `json:"id"`
	Path            string  `json:"path"`
	Size            int64   `json:"size_bytes"`
	Mtime           string  `json:"mtime"`
	BackupPath      *string `json:"backup_path"`
	RequiresRestart string  `json:"requires_restart"`
	Created         bool    `json:"created"`
}

// WriteFile replaces a file of the catalog with content, the value the
// request sent: only text is accepted. A file that exists is backed up
// first; a file that does not is created when the catalog allows it,
// with its folder, readable for its owner only.
//
// Errors: ErrUnknownFile, ErrInvalidContent, ErrTooLarge (content or the
// file there now over MaxBytes), ErrNotAFile, ErrNotFound (missing and
// not to be created), ErrNotWritable, and the file system's own errors,
// worded as Node words them.
func (s *Service) WriteFile(id string, content any) (*Written, error) {
	def, ok := s.lookup(id)
	if !ok {
		return nil, ErrUnknownFile
	}
	text, isText := content.(string)
	if !isText {
		return nil, ErrInvalidContent
	}
	data := []byte(text)
	if len(data) > MaxBytes {
		return nil, ErrTooLarge
	}
	// A file the editor could not open again, or a session secret the
	// console cannot start with, is not saved (L399)
	if !s.noContentChecks {
		if strings.IndexByte(text, 0) >= 0 {
			return nil, ErrBinary
		}
		if def.id == "console-session-secret" && !strongSecret(text) {
			return nil, ErrWeakSecret
		}
	}
	if def.readOnly && !s.noContentChecks {
		return nil, ErrReadOnly
	}
	if def.hostOnly && !s.noContentChecks {
		return nil, ErrHostOnlyFile
	}
	// The keys set on the host only stay as the env file has them (L410)
	if !s.noContentChecks && (def.id == "console-env" || def.id == "console-env-local") {
		if changesHostOnlyKeys(def.path(s), text) {
			return nil, ErrHostOnlyKey
		}
	}
	if !s.noContentChecks && def.id == "build-env" && changesBuildHostOnlyKeys(def.path(s), text) {
		return nil, ErrHostOnlyKey
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	path := resolve(def.path(s))
	existed := false
	info, err := os.Stat(path)
	switch {
	case err == nil:
		if !info.Mode().IsRegular() {
			return nil, ErrNotAFile
		}
		existed = true
		if info.Size() > MaxBytes {
			return nil, ErrTooLarge
		}
	case errors.Is(err, fs.ErrNotExist):
		if !def.canCreate {
			return nil, ErrNotFound
		}
	default:
		return nil, nodeError(err, "stat", path)
	}
	if !s.state(def, def.path(s)).writable {
		return nil, ErrNotWritable
	}

	var backup *string
	if existed {
		backup = s.writeBackup(path)
	}
	if err := fixedpath.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return nil, nodeError(err, "mkdir", filepath.Dir(path))
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return nil, nodeError(err, "open", path)
	}
	info, err = os.Stat(path)
	if err != nil {
		return nil, nodeError(err, "stat", path)
	}
	return &Written{
		ID: def.id, Path: path, Size: info.Size(), Mtime: mtimeOf(info),
		BackupPath: backup, RequiresRestart: def.requiresRestart, Created: !existed,
	}, nil
}

// writeBackup copies a file to "<path>.bak.<time>", the time as
// toISOString writes it with ":" and "." made "-", and removes the
// file's backups but the managedconfig.KeptBackups newest. A failed copy
// gives no backup and no error.
func (s *Service) writeBackup(path string) *string {
	if !exists(path) {
		return nil
	}
	stamp := strings.NewReplacer(":", "-", ".", "-").Replace(httpx.ISOTime(s.opts.Now()))
	backup := path + ".bak." + stamp
	if err := copyFile(path, backup); err != nil {
		return nil
	}
	// An old backup that cannot be removed goes at the next write
	_ = managedconfig.PruneBackups(path)
	return &backup
}

// RestoreBackup undoes a write: with created it removes the file, else it
// copies the backup back. The backup must be a "<path>.bak." file of the
// same catalog entry, given as a clean absolute path, and must exist.
//
// Errors: ErrUnknownFile, ErrInvalidBackup, and the file system's own.
func (s *Service) RestoreBackup(id, backupPath any, created bool) error {
	def, ok := s.lookup(id)
	if !ok {
		return ErrUnknownFile
	}
	if def.readOnly && !s.noContentChecks {
		return ErrReadOnly
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	target := resolve(def.path(s))
	if created {
		if err := os.Remove(target); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nodeError(err, "unlink", target)
		}
		return nil
	}
	backup, isText := backupPath.(string)
	if !isText || !strings.HasPrefix(backup, target+".bak.") {
		return ErrInvalidBackup
	}
	if resolve(backup) != backup || !exists(backup) {
		return ErrInvalidBackup
	}
	if err := copyFile(backup, target); err != nil {
		return nodeCopyError(err, backup, target)
	}
	return nil
}

// resolve is Node's path.resolve for one path: absolute and clean.
func resolve(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return abs
}

// copyFile copies a file as fs.copyFile does: the target gets the content
// and the mode of the source, and nothing happens when both are one file
// (a folder as the source fails only when it is read). The source is read
// whole before the target is touched, and the copy goes into a temporary
// file beside the target that then replaces it, so a copy that fails
// leaves the target as it was. Where the target cannot be replaced (a
// folder the console may not write, a file mounted on its own into a
// container), the copy is written over it.
func copyFile(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return err
	}
	if dstInfo, statErr := os.Stat(to); statErr == nil && os.SameFile(info, dstInfo) {
		return nil
	}
	data, err := io.ReadAll(src)
	if err != nil {
		return err
	}
	mode := info.Mode().Perm()
	if replaceFile(to, data, mode) == nil {
		return nil
	}
	if err := os.WriteFile(to, data, mode); err != nil {
		return err
	}
	return os.Chmod(to, mode)
}

// replaceFile writes data into a temporary file beside path and renames it
// over path. On failure the temporary file is gone and path is untouched.
func replaceFile(path string, data []byte, mode fs.FileMode) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Chmod(mode)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// mtimeOf is stats.mtime.toISOString(): Node rounds the time of the last
// change to the nearest millisecond.
func mtimeOf(info fs.FileInfo) string {
	return httpx.ISOTime(info.ModTime().Round(time.Millisecond))
}
