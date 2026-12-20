package updater

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

const (
	dockerHelperDirName     = "host-updater"
	dockerHelperFile        = "helper.json"
	dockerHelperRequestFile = "request.json"
	dockerHelperProgress    = "progress.json"
	dockerHelperResultFile  = "result.json"
	dockerHelperMaxBytes    = 4096
	dockerHelperStale       = 30 * time.Minute
)

// DockerHelperDir returns the bind-mounted folder shared with the host's
// neodesk-docker.sh systemd path unit (<DataDir>/host-updater). No docker
// socket is mounted into the container.
func DockerHelperDir(dataDir string) string {
	return filepath.Join(dataDir, dockerHelperDirName)
}

// DockerHelperConfig is helper.json written by neodesk-docker.sh on the host.
type DockerHelperConfig struct {
	Enabled         bool   `json:"enabled"`
	PreviousVersion string `json:"previous_version,omitempty"`
}

// DockerHelperRequest is request.json written by the container and consumed by
// neodesk-docker.sh run-update-request on the host.
type DockerHelperRequest struct {
	Action  string    `json:"action"`
	Version string    `json:"version,omitempty"`
	By      string    `json:"by,omitempty"`
	At      time.Time `json:"at"`
}

// DockerHelperProgress is progress.json written by the host updater while an
// update or rollback is running so the web console shows live progress across
// container restarts.
type DockerHelperProgress struct {
	Action    string    `json:"action"`
	Version   string    `json:"version"`
	Step      string    `json:"step"`
	StartedAt time.Time `json:"started_at"`
	At        time.Time `json:"at"`
}

// DockerHelperResult is result.json written by the host updater on completion.
type DockerHelperResult struct {
	From    string    `json:"from"`
	To      string    `json:"to"`
	Outcome string    `json:"outcome"`
	At      time.Time `json:"at"`
	Error   string    `json:"error,omitempty"`
}

// DockerHelperState summarizes the host updater state for the console UI.
type DockerHelperState struct {
	Enabled         bool                  `json:"enabled"`
	PreviousVersion string                `json:"previous_version,omitempty"`
	RequestWaiting  bool                  `json:"request_waiting"`
	Progress        *DockerHelperProgress `json:"progress,omitempty"`
	LastResult      *DockerHelperResult   `json:"last_result,omitempty"`
}

// DockerHelperStarted is returned by Service.Install when a Docker Compose
// install hands the update off to the host updater instead of refusing.
type DockerHelperStarted struct {
	HostUpdaterRequested bool   `json:"hostUpdaterRequested"`
	Version              string `json:"version"`
	Message              string `json:"message"`
}

var reDockerHelperVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

// DockerHelperReady reports whether this container is managed by the host
// neodesk-docker.sh updater (helper.json exists as a regular non-symlink file
// <= 4096 bytes with enabled: true, and the server is not in Kubernetes mode).
func (s *Service) DockerHelperReady() bool {
	if !s.ImageMode() || s.opts.Kubernetes || s.opts.DataDir == "" {
		return false
	}
	cfg, ok := readDockerHelperConfig(s.opts.DataDir)
	return ok && cfg.Enabled
}

// DockerHelperStatus reads helper.json, progress.json, result.json, and
// pending request state from <DataDir>/host-updater. Returns nil when the host
// updater is not enabled.
func (s *Service) DockerHelperStatus() *DockerHelperState {
	if !s.ImageMode() || s.opts.Kubernetes || s.opts.DataDir == "" {
		return nil
	}
	cfg, ok := readDockerHelperConfig(s.opts.DataDir)
	if !ok || !cfg.Enabled {
		return nil
	}
	dir := DockerHelperDir(s.opts.DataDir)
	st := &DockerHelperState{
		Enabled:         true,
		PreviousVersion: cfg.PreviousVersion,
	}
	if info, err := os.Lstat(filepath.Join(dir, dockerHelperRequestFile)); err == nil && info.Mode().IsRegular() {
		st.RequestWaiting = true
	}
	var prog DockerHelperProgress
	if err := readRegularJSON(dir, dockerHelperProgress, dockerHelperMaxBytes, &prog); err == nil {
		if !prog.StartedAt.IsZero() && s.opts.Now().Sub(prog.StartedAt) <= dockerHelperStale {
			st.Progress = &prog
		}
	}
	var res DockerHelperResult
	if err := readRegularJSON(dir, dockerHelperResultFile, maxControlJSONBytes, &res); err == nil && res.Outcome != "" {
		st.LastResult = &res
	}
	return st
}

// RequestDockerInstall verifies the latest release for the active channel and
// writes a validated install request to <DataDir>/host-updater/request.json.
func (s *Service) RequestDockerInstall(ctx context.Context, version, by string) (*DockerHelperStarted, error) {
	if !s.DockerHelperReady() {
		return nil, errors.New("host updater is not enabled for this Docker deployment")
	}
	if st := s.DockerHelperStatus(); st != nil && (st.Progress != nil || st.RequestWaiting) {
		return nil, ErrBusy
	}
	target := version
	if target == "" {
		rel, err := s.lookupRelease(ctx, "", true)
		if err != nil {
			return nil, err
		}
		if !rel.Trust.OK {
			return nil, errors.New(rel.Trust.Reason)
		}
		if s.Branch() == BranchDevelopment && rel.Tag == "dev" {
			target = "dev"
		} else {
			target = rel.Manifest.Version
		}
	}
	if err := validateDockerTargetVersion(target, s.Branch()); err != nil {
		return nil, err
	}
	if target != "dev" && CompareVersions(target, s.opts.Version) < 0 {
		return nil, fmt.Errorf("release %s is older than the running version %s", target, s.opts.Version)
	}
	req := DockerHelperRequest{
		Action:  ActionInstall,
		Version: target,
		By:      by,
		At:      s.opts.Now().UTC(),
	}
	if err := writeDockerHelperRequest(s.opts.DataDir, req); err != nil {
		return nil, err
	}
	return &DockerHelperStarted{
		HostUpdaterRequested: true,
		Version:              target,
		Message:              "Update requested; the host updater will pull and restart NeoDesk.",
	}, nil
}

// RequestDockerGoBack writes a go_back request to <DataDir>/host-updater/request.json.
func (s *Service) RequestDockerGoBack(by string) error {
	st := s.DockerHelperStatus()
	if st == nil || !st.Enabled {
		return errors.New("host updater is not enabled for this Docker deployment")
	}
	if st.Progress != nil || st.RequestWaiting {
		return ErrBusy
	}
	if st.PreviousVersion == "" {
		return errors.New("no previous version is available to roll back to")
	}
	return writeDockerHelperRequest(s.opts.DataDir, DockerHelperRequest{
		Action: ActionGoBack,
		By:     by,
		At:     s.opts.Now().UTC(),
	})
}

func validateDockerTargetVersion(version, branch string) error {
	if version == "dev" {
		if branch != BranchDevelopment {
			return errors.New("the dev tag is only allowed on the development channel")
		}
		return nil
	}
	if !reDockerHelperVersion.MatchString(version) {
		return fmt.Errorf("invalid target version %q", version)
	}
	return nil
}

func readDockerHelperConfig(dataDir string) (DockerHelperConfig, bool) {
	var cfg DockerHelperConfig
	dir := DockerHelperDir(dataDir)
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return cfg, false
	}
	if err := readRegularJSON(dir, dockerHelperFile, dockerHelperMaxBytes, &cfg); err != nil {
		return cfg, false
	}
	return cfg, true
}

func writeDockerHelperRequest(dataDir string, req DockerHelperRequest) error {
	dir := DockerHelperDir(dataDir)
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("host-updater folder %s is not a regular directory", dir)
	}
	return writeJSONAtomic(filepath.Join(dir, dockerHelperRequestFile), req, 0o640)
}
