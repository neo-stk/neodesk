package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Appliance update actions.
const (
	ActionInstall = "install"
	ActionGoBack  = "go_back"
)

// Appliance update steps written to progress.json so status survives restart.
const (
	StepDownload = "download"
	StepCheck    = "check"
	StepBackup   = "backup"
	StepInstall  = "install"
	StepGoBack   = "go_back"
)

// Appliance update outcomes written to last-result.json.
const (
	OutcomeInstalled  = "installed"
	OutcomeRolledBack = "rolled_back"
	OutcomeWentBack   = "went_back"
	OutcomeFailed     = "failed"
)

// Appliance failure/detail reasons.
const (
	ReasonNoSpace    = "no_space"
	ReasonIncomplete = "incomplete"
	// ReasonBackupLacks is an update that stopped because its backup could
	// not read everything (ApplianceResult.Missing).
	ReasonBackupLacks = "backup_lacks"
)

const (
	applianceRequestFile  = "appliance-request.json"
	applianceProgressFile = "appliance-progress.json"
	applianceResultFile   = "appliance-result.json"
	applianceRollbackFile = "appliance-rollback.json"
	// ApplianceRunLimit is the maximum time one root appliance update run takes.
	ApplianceRunLimit = 45 * time.Minute
	staleProgress     = time.Hour
	// spareBytes is headroom left free on disk during an appliance update.
	spareBytes int64 = 512 << 20
)

// Errors returned by ApplianceRun.
var (
	ErrNotNewer = errors.New("requested version is not newer than the running version")
	ErrNoSpace  = errors.New("not enough free disk space for the update")
)

// ApplianceDir returns the folder under dataDir holding appliance control files.
func ApplianceDir(dataDir string) string {
	return filepath.Join(dataDir, "updates")
}

// UploadDir returns the folder under dataDir holding an uploaded bundle until
// the root unit consumes it.
func UploadDir(dataDir string) string {
	return filepath.Join(ApplianceDir(dataDir), "appliance-upload")
}

// ApplianceRequest is written by the console and consumed once by the root unit.
type ApplianceRequest struct {
	Action  string    `json:"action"`
	Version string    `json:"version,omitempty"`
	Tag     string    `json:"tag,omitempty"`
	File    string    `json:"file,omitempty"`
	By      string    `json:"by,omitempty"`
	At      time.Time `json:"at"`
	// AcceptMissing are the tables and parts this one update may go on
	// without in its backup, as the last result named them.
	AcceptMissing []string `json:"accept_missing,omitempty"`
}

// MissingPart is a table or a part of the data a backup could not read.
type MissingPart struct {
	Name string `json:"name"`
	// Label is the console's word for the table, set only in its answers.
	Label  string `json:"label,omitempty"`
	Reason string `json:"reason"`
}

// BackupLacksError stops an update: its backup lacks Missing.
type BackupLacksError struct{ Missing []MissingPart }

func (e *BackupLacksError) Error() string {
	items := make([]string, len(e.Missing))
	for i, m := range e.Missing {
		items[i] = m.Name + " (" + m.Reason + ")"
	}
	return "the backup before the update lacks " + strings.Join(items, ", ")
}

// ApplianceProgress tracks the currently executing step across restarts.
type ApplianceProgress struct {
	Action    string    `json:"action"`
	Version   string    `json:"version"`
	Step      string    `json:"step"`
	StartedAt time.Time `json:"started_at"`
	At        time.Time `json:"at"`
}

// ApplianceResult records the last completed appliance update or rollback.
type ApplianceResult struct {
	From      string    `json:"from"`
	To        string    `json:"to"`
	Outcome   string    `json:"outcome"`
	At        time.Time `json:"at"`
	Reason    string    `json:"reason,omitempty"`
	NeedBytes int64     `json:"need_bytes,omitempty"`
	FreeBytes int64     `json:"free_bytes,omitempty"`
	Error     string    `json:"error,omitempty"`
	// Missing is what the backup could not read (ReasonBackupLacks)
	Missing []MissingPart `json:"missing,omitempty"`
}

// ApplianceRollbackInfo tells the console whether Go back is available.
type ApplianceRollbackInfo struct {
	PreviousVersion string    `json:"previous_version"`
	CreatedAt       time.Time `json:"created_at"`
}

// WriteApplianceRequest writes a new appliance update or go-back request.
func WriteApplianceRequest(dataDir string, req ApplianceRequest) error {
	if req.Action == "" {
		req.Action = ActionInstall
	}
	if req.At.IsZero() {
		req.At = time.Now().UTC()
	}
	return writeJSONAtomic(filepath.Join(ApplianceDir(dataDir), applianceRequestFile), req, 0o640)
}

// ApplianceRequestWaits reports whether an appliance request is waiting.
func ApplianceRequestWaits(dataDir string) bool {
	_, err := os.Lstat(filepath.Join(ApplianceDir(dataDir), applianceRequestFile))
	return err == nil
}

// TakeApplianceRequest atomically reads and unlinks appliance-request.json.
func TakeApplianceRequest(dataDir string) (ApplianceRequest, error) {
	var req ApplianceRequest
	err := takeRegularJSON(ApplianceDir(dataDir), applianceRequestFile, maxControlJSONBytes, &req)
	return req, err
}

// WriteApplianceProgress writes the current update step.
func WriteApplianceProgress(dataDir string, p ApplianceProgress) error {
	return writeJSONAtomic(filepath.Join(ApplianceDir(dataDir), applianceProgressFile), p, 0o644)
}

// ReadApplianceProgress returns the active progress, or nil when none or stale.
func ReadApplianceProgress(dataDir string) *ApplianceProgress {
	var p ApplianceProgress
	if err := readRegularJSON(ApplianceDir(dataDir), applianceProgressFile, maxControlJSONBytes, &p); err != nil {
		return nil
	}
	if p.StartedAt.IsZero() || time.Since(p.StartedAt) > staleProgress {
		return nil
	}
	return &p
}

// ClearApplianceProgress removes the progress marker file.
func ClearApplianceProgress(dataDir string) {
	_ = os.Remove(filepath.Join(ApplianceDir(dataDir), applianceProgressFile))
}

// WriteApplianceResult records the outcome of an appliance update or go-back.
func WriteApplianceResult(dataDir string, res ApplianceResult) error {
	return writeJSONAtomic(filepath.Join(ApplianceDir(dataDir), applianceResultFile), res, 0o644)
}

// ReadApplianceResult reads the last appliance update result, or nil if absent.
func ReadApplianceResult(dataDir string) *ApplianceResult {
	var res ApplianceResult
	if err := readRegularJSON(ApplianceDir(dataDir), applianceResultFile, maxControlJSONBytes, &res); err != nil {
		return nil
	}
	return &res
}

// WriteApplianceRollback records the rollback target visible to the console.
func WriteApplianceRollback(dataDir string, info *ApplianceRollbackInfo) error {
	path := filepath.Join(ApplianceDir(dataDir), applianceRollbackFile)
	if info == nil || info.PreviousVersion == "" {
		err := os.Remove(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return writeJSONAtomic(path, info, 0o644)
}

// ReadApplianceRollback returns rollback metadata if a rollback snapshot exists.
func ReadApplianceRollback(dataDir string) *ApplianceRollbackInfo {
	var info ApplianceRollbackInfo
	if err := readRegularJSON(ApplianceDir(dataDir), applianceRollbackFile, maxControlJSONBytes, &info); err != nil {
		return nil
	}
	if info.PreviousVersion == "" {
		return nil
	}
	return &info
}

// WriteUpload verifies an uploaded tar bundle against keys and arch before
// storing it in UploadDir so invalid or unsigned files never reach the root unit.
func WriteUpload(dataDir string, r io.Reader, keys Keys, arch string) (*BundleManifestData, string, error) {
	if len(keys) == 0 {
		return nil, "", ErrNoKey
	}
	if err := os.MkdirAll(ApplianceDir(dataDir), 0o750); err != nil {
		return nil, "", err
	}
	dir := UploadDir(dataDir)
	if err := os.RemoveAll(dir); err != nil {
		return nil, "", err
	}
	if err := os.Mkdir(dir, 0o750); err != nil {
		return nil, "", err
	}
	part := filepath.Join(dir, "upload.part")
	out, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, "", err
	}
	n, err := io.Copy(out, io.LimitReader(r, bundleFileLimit+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	fail := func(e error) (*BundleManifestData, string, error) {
		_ = os.RemoveAll(dir)
		return nil, "", e
	}
	if err != nil {
		return fail(err)
	}
	if n > bundleFileLimit {
		return fail(fmt.Errorf("%w: upload exceeds size limit", ErrBadBundle))
	}
	m, err := CheckBundle(part, keys, arch)
	if err != nil {
		return fail(err)
	}
	name := BundleName(m.Version, m.Arch)
	if err := os.Rename(part, filepath.Join(dir, name)); err != nil {
		return fail(err)
	}
	return m, name, nil
}

// ApplianceRun executes an appliance update or go-back request as root.
type ApplianceRun struct {
	DataDir string
	// WorkDir is root's private working folder for unpacking bundles.
	WorkDir string
	// Version is the running version, Arch is runtime.GOARCH (e.g. amd64).
	Version string
	Arch    string
	// Keys are the trusted release public keys.
	Keys Keys
	// Download fetches the appliance bundle for req.Version/req.Tag into dest.
	Download func(ctx context.Context, version, tag, dest string) error
	// BundleSize estimates the bundle download size (0 falls back to default estimate).
	BundleSize func(ctx context.Context, version, tag string) int64
	// Backup makes a pre-update backup and saves the rollback snapshot. A
	// backup that lacks more than accept is a *BackupLacksError.
	Backup func(ctx context.Context, fromVersion string, accept []string) error
	// Install applies the verified extracted bundle in dir and verifies health;
	// on health failure it rolls back to the previous binary and DB.
	Install func(ctx context.Context, dir string) error
	// GoBack restores the previous binary, DB backup, and appliance files.
	GoBack func(ctx context.Context) error
	// Installed returns the version string reported by the installed server binary.
	Installed func(ctx context.Context) string
	// DatabaseBytes returns the size of SQLite database files (+ WAL/SHM), 0 for Postgres.
	DatabaseBytes func() int64
	// Free returns free bytes and filesystem ID for dir; nil uses StatFree.
	Free func(dir string) (free int64, fsID uint64, err error)
	Now  func() time.Time
	Logf func(string, ...any)
}

func (a ApplianceRun) now() time.Time {
	if a.Now != nil {
		return a.Now().UTC()
	}
	return time.Now().UTC()
}

func (a ApplianceRun) logf(format string, v ...any) {
	if a.Logf != nil {
		a.Logf(format, v...)
	}
}

// Run carries out req, tracks progress, writes last-result.json, and removes progress.json.
func (a ApplianceRun) Run(ctx context.Context, req ApplianceRequest) (ApplianceResult, error) {
	started := a.now()
	step := func(s, ver string) {
		if err := WriteApplianceProgress(a.DataDir, ApplianceProgress{
			Action:    req.Action,
			Version:   ver,
			Step:      s,
			StartedAt: started,
			At:        a.now(),
		}); err != nil {
			a.logf("WARN: write progress: %v", err)
		}
		a.logf("%s %s", s, ver)
	}
	defer ClearApplianceProgress(a.DataDir)
	if req.Action == "" {
		req.Action = ActionInstall
	}

	var res ApplianceResult
	var err error
	switch req.Action {
	case ActionInstall:
		res, err = a.install(ctx, req, step)
	case ActionGoBack:
		step(StepGoBack, "")
		res, err = a.goBack(ctx)
	default:
		err = fmt.Errorf("unknown appliance action %q", req.Action)
		res = ApplianceResult{From: a.Version, To: req.Version, Outcome: OutcomeFailed}
	}
	res.At = a.now()
	if err != nil {
		res.Error = err.Error()
	}
	if werr := WriteApplianceResult(a.DataDir, res); werr != nil {
		a.logf("WARN: write result: %v", werr)
	}
	return res, err
}

func (a ApplianceRun) install(ctx context.Context, req ApplianceRequest, step func(string, string)) (ApplianceResult, error) {
	failed := ApplianceResult{From: a.Version, To: req.Version, Outcome: OutcomeFailed}
	if req.Version != "" && CompareVersions(req.Version, a.Version) <= 0 {
		return failed, fmt.Errorf("%w: %s (running %s)", ErrNotNewer, req.Version, a.Version)
	}
	if err := os.RemoveAll(a.WorkDir); err != nil {
		return failed, err
	}
	if err := os.MkdirAll(a.WorkDir, 0o700); err != nil {
		return failed, err
	}
	defer os.RemoveAll(a.WorkDir)

	bundle := filepath.Join(a.WorkDir, "bundle.tar")
	step(StepDownload, req.Version)

	uploadName := filepath.Base(req.File)
	uploadPath := filepath.Join(UploadDir(a.DataDir), uploadName)
	size := int64(0)
	if req.File != "" {
		if info, err := os.Lstat(uploadPath); err == nil {
			size = info.Size()
		}
	} else if a.BundleSize != nil {
		size = a.BundleSize(ctx, req.Version, req.Tag)
	}
	if size <= 0 {
		// Default conservative bundle size estimate (150 MiB) when unknown.
		size = 150 << 20
	}
	if size > bundleFileLimit {
		size = bundleFileLimit
	}
	if res, err := a.room(2*size, failed); err != nil {
		return res, err
	}

	if req.File != "" {
		err := copyUpload(UploadDir(a.DataDir), uploadName, bundle)
		_ = os.RemoveAll(UploadDir(a.DataDir))
		if err != nil {
			return failed, fmt.Errorf("uploaded bundle: %w", err)
		}
	} else {
		if a.Download == nil {
			return failed, errors.New("no bundle downloader configured")
		}
		if err := a.Download(ctx, req.Version, req.Tag, bundle); err != nil {
			return failed, err
		}
	}

	step(StepCheck, req.Version)
	dir := filepath.Join(a.WorkDir, "files")
	m, err := ExtractBundle(bundle, dir, a.Keys, a.Arch)
	if err != nil {
		return failed, err
	}
	_ = os.Remove(bundle)
	if req.Version != "" && m.Version != req.Version {
		return failed, fmt.Errorf("%w: requested %s, bundle contains %s", ErrBadBundle, req.Version, m.Version)
	}
	targetVersion := m.Version
	failed.To = targetVersion
	if CompareVersions(targetVersion, a.Version) <= 0 {
		return failed, fmt.Errorf("%w: %s (running %s)", ErrNotNewer, targetVersion, a.Version)
	}
	if res, err := a.room(0, failed); err != nil {
		return res, err
	}

	step(StepBackup, targetVersion)
	if a.Backup != nil {
		if err := a.Backup(ctx, a.Version, req.AcceptMissing); err != nil {
			var lacks *BackupLacksError
			if errors.As(err, &lacks) {
				failed.Reason, failed.Missing = ReasonBackupLacks, lacks.Missing
			}
			return failed, fmt.Errorf("pre-update backup: %w", err)
		}
	}

	step(StepInstall, targetVersion)
	ierr := a.Install(ctx, dir)
	got := ""
	if a.Installed != nil {
		got = strings.TrimSpace(a.Installed(ctx))
	}
	switch got {
	case targetVersion:
		res := ApplianceResult{From: a.Version, To: targetVersion, Outcome: OutcomeInstalled}
		if ierr != nil {
			res.Reason = ReasonIncomplete
			return res, ierr
		}
		return res, nil
	case a.Version:
		if ierr == nil {
			ierr = errors.New("the new version did not stay installed")
		}
		return ApplianceResult{From: a.Version, To: targetVersion, Outcome: OutcomeRolledBack}, ierr
	default:
		if ierr == nil {
			ierr = fmt.Errorf("installed server reported version %q", got)
		}
		return failed, ierr
	}
}

func (a ApplianceRun) goBack(ctx context.Context) (ApplianceResult, error) {
	if a.GoBack == nil {
		return ApplianceResult{From: a.Version, Outcome: OutcomeFailed}, errors.New("go-back handler is not configured")
	}
	err := a.GoBack(ctx)
	got := ""
	if a.Installed != nil {
		got = strings.TrimSpace(a.Installed(ctx))
	}
	if got != "" && got != a.Version && err == nil {
		return ApplianceResult{From: a.Version, To: got, Outcome: OutcomeWentBack}, nil
	}
	if err == nil {
		err = errors.New("the previous version did not come back")
	}
	return ApplianceResult{From: a.Version, To: got, Outcome: OutcomeFailed}, err
}

func (a ApplianceRun) room(workBytes int64, failed ApplianceResult) (ApplianceResult, error) {
	freeFn := a.Free
	if freeFn == nil {
		freeFn = func(dir string) (int64, uint64, error) {
			f, _, id, err := StatFree(dir)
			return f, id, err
		}
	}
	dbBytes := int64(0)
	if a.DatabaseBytes != nil {
		dbBytes = a.DatabaseBytes()
	}
	type need struct {
		dir         string
		bytes, have int64
	}
	byFS := map[uint64]*need{}
	var order []uint64
	for _, n := range []need{{dir: a.WorkDir, bytes: workBytes}, {dir: a.DataDir, bytes: 2 * dbBytes}} {
		dir := n.dir
		for {
			if _, err := os.Stat(dir); err == nil || dir == filepath.Dir(dir) {
				break
			}
			dir = filepath.Dir(dir)
		}
		have, fsID, err := freeFn(dir)
		if err != nil {
			return failed, fmt.Errorf("check free disk space in %s: %w", dir, err)
		}
		if byFS[fsID] == nil {
			byFS[fsID] = &need{dir: dir, have: have}
			order = append(order, fsID)
		}
		byFS[fsID].bytes += n.bytes
	}
	for _, fsID := range order {
		n := byFS[fsID]
		if want := n.bytes + spareBytes; n.have < want {
			res := failed
			res.Reason, res.NeedBytes, res.FreeBytes = ReasonNoSpace, want, n.have
			return res, fmt.Errorf("%w: %d bytes free in %s, need %d", ErrNoSpace, n.have, n.dir, want)
		}
	}
	return ApplianceResult{}, nil
}

func copyUpload(dir, name, to string) error {
	in, err := openRegular(dir, name)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrBadBundle, err)
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > bundleFileLimit {
		return fmt.Errorf("%w: not a regular file of valid bundle size", ErrBadBundle)
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// DownloadApplianceBundle downloads neodesk-appliance-VERSION-linux-ARCH.tar
// from GitHub release tag (or latest channel release when tag is empty) into dest.
func (s *Service) DownloadApplianceBundle(ctx context.Context, version, tag, dest string) error {
	owner, repo := s.Owner(), s.Repo()
	if tag == "" && version != "" {
		tag = "v" + strings.TrimPrefix(version, "v")
	}
	rel, err := s.lookupRelease(ctx, tag, true)
	if err != nil {
		return err
	}
	if !rel.Trust.OK {
		return errors.New(rel.Trust.Reason)
	}
	if version == "" {
		version = rel.Manifest.Version
	}
	bundleName := BundleName(version, s.opts.GOARCH)
	// Look up the asset download URL from the GitHub release response.
	body, err := s.gh.apiGet(ctx, "/repos/"+owner+"/"+repo+"/releases/tags/"+rel.Tag, true)
	if err != nil {
		return err
	}
	var gr githubRelease
	if err := json.Unmarshal(body, &gr); err != nil {
		return err
	}
	var assetURL string
	for _, a := range gr.Assets {
		if a.Name == bundleName {
			assetURL = a.URL
			break
		}
	}
	if assetURL == "" {
		return fmt.Errorf("release %s does not include %s", rel.Tag, bundleName)
	}
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	rf := releaseFile{owner: owner, repo: repo, tag: rel.Tag, name: bundleName}
	_, derr := s.gh.download(ctx, assetURL, rf, bundleFileLimit, out)
	cerr := out.Close()
	if derr != nil {
		_ = os.Remove(dest)
		return derr
	}
	if cerr != nil {
		_ = os.Remove(dest)
		return cerr
	}
	return nil
}

// LookupApplianceRelease returns the latest release metadata for the active channel.
func (s *Service) LookupApplianceRelease(ctx context.Context, bypassCache bool) (*Release, error) {
	return s.lookupRelease(ctx, "", bypassCache)
}
