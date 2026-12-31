// Package companionupdates gives installed NeoDesk Companions their updates
// from this server:
//
//   - the automatic import of new Companion releases (Run), which an admin
//     can pause (companionreleases.AutoImportState), and in embedded mode
//     a rebuild at the new release's tag of every profile that installed
//     Companions used in the last RecentDays;
//   - the answer to a Companion's heartbeat (Answer): which version it can
//     update to and where the files are;
//   - which Companions run which version (Versions), from the heartbeats.
//
// The files themselves are served on the client API port (Files), and with
// them those of NeoDesk Headless (ServeHeadless), whose release
// clientrelease keeps.
//
// Generic Companions take a release of the client fork, checked with the
// Companion release key compiled into them (manifest.sig over the manifest
// as signed). Embedded Companions take their profile's newest build,
// checked with this console's custom.txt key (generator.EmbeddedManifest).
package companionupdates

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/clientrelease"
	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
	"github.com/neodeskapp/neodesk/neodesk-server/console/generator"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The kinds of installed Companion that get updates.
const (
	KindGeneric  = "generic"
	KindEmbedded = "embedded"
)

// Where the files of an update are, below the client API.
const (
	PathPrefix   = "/api/companion-update/"
	GenericPath  = PathPrefix + KindGeneric + "/"
	EmbeddedPath = PathPrefix + KindEmbedded + "/"
	// HeadlessPath is where NeoDesk Headless looks for its own, by the tag
	// of the release.
	HeadlessPath = "/api/headless-update/"
)

const (
	// RecentDays is how long after its last heartbeat a profile's
	// Companions count as installed for the rebuild at a new release.
	RecentDays = 90
	// seenFile keeps the heartbeats' versions across restarts.
	seenFile = "companion-updates-seen.json"
	// flushEvery is how often the versions are written to seenFile.
	flushEvery = 5 * time.Minute
	// rebuildTimeout bounds the source sync and the queueing of a rebuild.
	rebuildTimeout = 30 * time.Minute
)

// Logger takes the service's log lines.
type Logger interface {
	Info(args ...any)
	Warn(args ...any)
}

// Options are the service's parts.
type Options struct {
	Releases  *companionreleases.Service
	Generator *generator.Service
	Store     *store.DB
	// Headless is the release NeoDesk Headless can update to
	// (clientrelease.Service.Headless). Nil serves none.
	Headless func() *clientrelease.HeadlessRelease
	// DataDir holds seenFile.
	DataDir string
	// Lease says whether this instance runs the automatic import (one of
	// several sharing a database). Nil runs it.
	Lease func() bool
	Log   Logger
	Now   func() time.Time
	// Audit records an import or a rebuild the automatic import made.
	Audit func(ctx context.Context, action, details string)
	// SyncPeers brings the console's device table up to date with the
	// server's before the rollout reads it, so a Companion is listed once
	// its device is known to the server (devicegroups.SyncServerPeers).
	// Nil skips it.
	SyncPeers func(ctx context.Context)
}

// Service is safe for concurrent use.
type Service struct {
	opts Options

	mu    sync.Mutex
	seen  map[string]Seen
	dirty bool
}

// Seen is what a Companion said in its last heartbeat.
type Seen struct {
	Kind    string     `json:"kind"`
	Version string     `json:"version"`
	Bundle  string     `json:"bundle,omitempty"`
	At      httpx.Time `json:"at"`
}

// New returns a Service and reads the versions kept from before.
func New(opts Options) *Service {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	s := &Service{opts: opts, seen: map[string]Seen{}}
	if raw, err := os.ReadFile(s.seenPath()); err == nil {
		_ = json.Unmarshal(raw, &s.seen)
	}
	return s
}

func (s *Service) seenPath() string { return filepath.Join(s.opts.DataDir, seenFile) }

// Releases is the release cache the service serves from.
func (s *Service) Releases() *companionreleases.Service { return s.opts.Releases }

// LatestTag is the tag of the newest imported release, "" for none.
func (s *Service) LatestTag() string {
	for _, r := range s.opts.Releases.ListCached() {
		if companionreleases.TagVersion(r.Tag) != "" {
			return r.Tag
		}
	}
	return ""
}

// Query is what a Companion's heartbeat says about it.
type Query struct {
	DeviceID       string
	Kind           string
	Version        string
	Bundle         string
	Identity       string
	Platform       string
	Arch           string
	Format         string
	Protocol       int
	FailedManifest string
}

// Update names the selected version and the path of its files below the
// client API. Rollout offers also bind the manifest and starting version.
type Update struct {
	Kind     string `json:"kind"`
	Version  string `json:"version"`
	Base     string `json:"base"`
	From     string `json:"from,omitempty"`
	Digest   string `json:"manifest_sha256,omitempty"`
	Rollback bool   `json:"rollback,omitempty"`
}

// Answer records the heartbeat and selects an update. A group pin takes
// precedence over the automatic higher-version selection. Embedded
// Companions get builds of their own profile.
func (s *Service) Answer(ctx context.Context, q Query) *Update {
	if q.Kind != KindGeneric && q.Kind != KindEmbedded {
		return nil
	}
	s.note(q)
	if update, managed := s.rolloutAnswer(ctx, q); managed {
		return update
	}
	var version, base string
	switch q.Kind {
	case KindGeneric:
		signed, ok := s.opts.Releases.Updates().LatestSigned()
		if !ok {
			return nil
		}
		version, base = companionreleases.TagVersion(signed.Tag), GenericPath+signed.Tag+"/"
	case KindEmbedded:
		if s.opts.Generator == nil || q.Bundle == "" {
			return nil
		}
		release, ok, err := s.opts.Generator.EmbeddedUpdate(ctx, q.Bundle)
		if err != nil || !ok {
			return nil
		}
		version, base = release.Version, EmbeddedPath+release.Bundle+"/"
	}
	if version == "" || companionreleases.CompareVersions(version, q.Version) <= 0 {
		return nil
	}
	return &Update{Kind: q.Kind, Version: version, Base: base}
}

// note keeps what the heartbeat said.
func (s *Service) note(q Query) {
	if q.DeviceID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen[q.DeviceID] = Seen{Kind: q.Kind, Version: truncate(q.Version, 64), Bundle: truncate(q.Bundle, 128), At: httpx.TimeOf(s.opts.Now().UTC())}
	s.dirty = true
}

func truncate(text string, n int) string {
	if len(text) > n {
		return text[:n]
	}
	return text
}

// RecentBundle reports whether a Companion of the profile sent a heartbeat
// in the last RecentDays.
func (s *Service) RecentBundle(bundleID string) bool {
	since := s.opts.Now().Add(-RecentDays * 24 * time.Hour)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, seen := range s.seen {
		if seen.Kind == KindEmbedded && seen.Bundle == bundleID && seen.At.After(since) {
			return true
		}
	}
	return false
}

// VersionCount is how many Companions of a kind run a version.
type VersionCount struct {
	Kind    string `json:"kind"`
	Version string `json:"version"`
	Count   int    `json:"count"`
}

// Versions counts the Companions seen in the last RecentDays by kind and
// version, the highest version first. A Companion that reports no version
// counts under "".
func (s *Service) Versions() []VersionCount {
	since := s.opts.Now().Add(-RecentDays * 24 * time.Hour)
	counts := map[[2]string]int{}
	s.mu.Lock()
	for _, seen := range s.seen {
		if seen.At.After(since) {
			counts[[2]string{seen.Kind, seen.Version}]++
		}
	}
	s.mu.Unlock()
	out := make([]VersionCount, 0, len(counts))
	for key, n := range counts {
		out = append(out, VersionCount{Kind: key[0], Version: key[1], Count: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return companionreleases.CompareVersions(out[i].Version, out[j].Version) > 0
	})
	return out
}

// Flush writes the versions when they changed, and drops Companions not
// seen for twice RecentDays.
func (s *Service) Flush() error {
	cutoff := s.opts.Now().Add(-2 * RecentDays * 24 * time.Hour)
	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return nil
	}
	for id, seen := range s.seen {
		if seen.At.Before(cutoff) {
			delete(s.seen, id)
		}
	}
	raw, err := json.Marshal(s.seen)
	s.dirty = false
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.opts.DataDir, 0o750); err != nil {
		return err
	}
	tmp := s.seenPath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, s.seenPath())
}

// RunFlush writes the versions every flushEvery and once more at the end.
func (s *Service) RunFlush(ctx context.Context) {
	ticker := time.NewTicker(flushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = s.Flush()
			return
		case <-ticker.C:
			if err := s.Flush(); err != nil && s.opts.Log != nil {
				s.opts.Log.Warn("Companion versions not written:", err.Error())
			}
		}
	}
}

// Run is the automatic import: a look AutoImportFirst after the start,
// then every AutoImportInterval, by the instance that holds the lease.
func (s *Service) Run(ctx context.Context) {
	wait := s.firstLook()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = companionreleases.AutoImportInterval
		if s.opts.Lease != nil && !s.opts.Lease() {
			continue
		}
		s.Look(ctx)
	}
}

// firstLook is how long the first look waits after the start: longer when
// the server ended during the last import, which the log says.
func (s *Service) firstLook() time.Duration {
	tag := s.opts.Releases.Unfinished()
	if tag == "" {
		return companionreleases.AutoImportFirst
	}
	if s.opts.Log != nil && !s.opts.Releases.AutoImport().Paused {
		s.opts.Log.Warn("The last import of NeoDesk Companion release " + tag + " didn't finish: the server ended during it. The automatic import tries again in an hour; importing by hand works before that.")
	}
	return companionreleases.AutoImportRetry
}

// Look runs one look of the automatic import and, after an import, the
// rebuild of the embedded profiles. It returns the tag it imported. A
// server with a release key of its own also imports the official release
// generic Companions update to (companionreleases.ImportOfficial).
func (s *Service) Look(ctx context.Context) string {
	s.lookOfficial(ctx)
	imported, _, err := s.opts.Releases.ImportIfDue(ctx)
	if err != nil {
		if s.opts.Log != nil {
			s.opts.Log.Warn("Companion release import failed:", err.Error())
		}
		return ""
	}
	if imported == nil {
		return ""
	}
	if s.opts.Log != nil {
		s.opts.Log.Info("Imported NeoDesk Companion release " + imported.Tag)
	}
	if s.opts.Audit != nil {
		s.opts.Audit(ctx, "generic_agent_release_imported", "Imported NeoDesk Companion release "+imported.Tag+" automatically")
	}
	s.Rebuild(ctx, imported.Tag)
	return imported.Tag
}

// lookOfficial imports the newest official release on a server with a
// release key of its own.
func (s *Service) lookOfficial(ctx context.Context) {
	imported, err := s.opts.Releases.ImportOfficial(ctx, true)
	switch {
	case err != nil:
		if s.opts.Log != nil {
			s.opts.Log.Warn("Official Companion release import failed:", err.Error())
		}
	case imported != nil:
		if s.opts.Log != nil {
			s.opts.Log.Info("Imported official NeoDesk Companion release " + imported.Tag + " for the updates of generic Companions")
		}
		if s.opts.Audit != nil {
			s.opts.Audit(ctx, "generic_agent_release_imported", "Imported official NeoDesk Companion release "+imported.Tag+" automatically, for the updates of generic Companions")
		}
	}
}

// Rebuild queues the embedded profiles' builds at a release's tag (embedded
// mode only; the generator does nothing otherwise).
func (s *Service) Rebuild(ctx context.Context, tag string) []string {
	if s.opts.Generator == nil || !s.opts.Generator.Embedded() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rebuildTimeout)
	defer cancel()
	queued, err := s.opts.Generator.RebuildForRelease(ctx, tag, s.RecentBundle)
	if err != nil {
		if s.opts.Log != nil {
			s.opts.Log.Warn("Embedded Companion rebuild for "+tag+" not queued:", err.Error())
		}
		return nil
	}
	if len(queued) > 0 && s.opts.Audit != nil {
		s.opts.Audit(ctx, "companion_embedded_rebuild", "Queued embedded Companion builds at "+tag+" for "+strings.Join(queued, ", "))
	}
	return queued
}
