package companionupdates

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
	"github.com/neodeskapp/neodesk/neodesk-server/console/generator"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

const (
	Pilot      = "pilot"
	Production = "production"
	rolloutKey = "companion_update_rollout"
	// approvalKey holds the approval switch in a row of its own, so the
	// rollout row keeps the bare pins shape a 4.3.1 server still reads
	// (neodeskapp/neodesk#1239).
	approvalKey = "companion_update_require_approval"
)

var ErrRollout = errors.New("companion rollout")
var rolloutVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*)?$`)

func rolloutError(message string) error { return fmt.Errorf("%w: %s", ErrRollout, message) }

type releasePin struct {
	Tag      string           `json:"tag"`
	Version  string           `json:"version"`
	Generic  string           `json:"generic,omitempty"`
	Embedded map[string]build `json:"embedded,omitempty"`
	From     string           `json:"rollback_from,omitempty"`
	At       int64            `json:"at"`
}

type build struct {
	Generation string `json:"generation"`
	Digest     string `json:"digest"`
}

type pins map[string]releasePin

type RolloutGroup struct {
	Name         string         `json:"name"`
	Tag          string         `json:"tag"`
	Version      string         `json:"version"`
	RollbackFrom string         `json:"rollback_from"`
	RollbackTags []string       `json:"rollback_tags"`
	Results      map[string]int `json:"results"`
}

type RolloutDevice struct {
	DeviceID   string    `json:"device_id"`
	Group      string    `json:"group"`
	Kind       string    `json:"kind"`
	Version    string    `json:"version"`
	Platform   string    `json:"platform"`
	Assignable bool      `json:"assignable"`
	Result     string    `json:"result"`
	SeenAt     time.Time `json:"seen_at"`

	bundle, arch, format string
	failedManifest       string
	protocol             int
}

type Rollout struct {
	Groups   []RolloutGroup  `json:"groups"`
	Devices  []RolloutDevice `json:"devices"`
	Releases []string        `json:"releases"`
	// RequireApproval makes an ungrouped device follow the Production pin
	// instead of taking the newest release by itself.
	RequireApproval bool `json:"require_approval"`
	// ApprovedTag is the release ungrouped devices update to while approval
	// is on: the Production pin's tag, "" when none is pinned.
	ApprovedTag string `json:"approved_tag"`
}

// rolloutDoc is the rollout state held in memory: the group pins and whether
// an ungrouped device needs approval before it updates. It is stored as two
// settings rows, so the pins row keeps the bare map shape an older server
// reads (readDoc/changeDoc); it is never the shape of a row.
type rolloutDoc struct {
	Groups          pins
	RequireApproval bool
}

type rolloutReader interface {
	QueryRow(context.Context, string, ...any) *sql.Row
	Query(context.Context, string, ...any) (*sql.Rows, error)
}

func readDoc(ctx context.Context, db rolloutReader) (rolloutDoc, error) {
	doc := rolloutDoc{Groups: pins{}}
	var raw string
	err := db.QueryRow(ctx, "SELECT value FROM settings WHERE key = ?", rolloutKey).Scan(&raw)
	if err == nil {
		var m pins
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return rolloutDoc{Groups: pins{}}, err
		}
		if m != nil {
			doc.Groups = m
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return doc, err
	}
	var approval string
	err = db.QueryRow(ctx, "SELECT value FROM settings WHERE key = ?", approvalKey).Scan(&approval)
	if err == nil {
		doc.RequireApproval = approval == "true"
	} else if !errors.Is(err, sql.ErrNoRows) {
		return doc, err
	}
	return doc, nil
}

func readPins(ctx context.Context, db rolloutReader) (pins, error) {
	doc, err := readDoc(ctx, db)
	return doc.Groups, err
}

func (s *Service) changeDoc(ctx context.Context, change func(*store.Tx, *rolloutDoc) error) error {
	return s.opts.Store.InTx(ctx, func(tx *store.Tx) error {
		// Serialize assignments and pin changes on the shared settings row.
		if _, err := tx.Exec(ctx, "INSERT INTO settings (key, value) VALUES (?, '{}') ON CONFLICT (key) DO NOTHING", rolloutKey); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE settings SET value = value WHERE key = ?", rolloutKey); err != nil {
			return err
		}
		doc, err := readDoc(ctx, tx)
		if err != nil {
			return err
		}
		if err := change(tx, &doc); err != nil {
			return err
		}
		// The pins row keeps the bare map shape older servers read.
		raw, err := json.Marshal(doc.Groups)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE settings SET value = ? WHERE key = ?", string(raw), rolloutKey); err != nil {
			return err
		}
		approval := "false"
		if doc.RequireApproval {
			approval = "true"
		}
		_, err = tx.Exec(ctx, "INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value", approvalKey, approval)
		return err
	})
}

func (s *Service) changeRollout(ctx context.Context, change func(*store.Tx, pins) error) error {
	return s.changeDoc(ctx, func(tx *store.Tx, doc *rolloutDoc) error {
		return change(tx, doc.Groups)
	})
}

// SetApproval turns approval on or off. Turning it on pins Production, when
// it has no release yet, to the newest imported signed release at that
// moment, so ungrouped devices have something to follow at once; with
// nothing imported yet Production stays empty and they wait. A release
// Production is pinned to stays.
func (s *Service) SetApproval(ctx context.Context, on bool) error {
	var newest releasePin
	if on {
		if signed, ok := s.opts.Releases.Updates().LatestSigned(); ok {
			pin, err := s.releasePin(ctx, signed.Tag)
			if err != nil && !errors.Is(err, ErrRollout) {
				return err
			}
			newest = pin
		}
	}
	return s.changeDoc(ctx, func(tx *store.Tx, doc *rolloutDoc) error {
		doc.RequireApproval = on
		if newest.Tag != "" && doc.Groups[Production].Tag == "" {
			newest.At = s.opts.Now().UnixMilli()
			doc.Groups[Production] = newest
		}
		return nil
	})
}

func validGroup(group string) bool { return group == Pilot || group == Production }

// Assign moves a Companion that has reported its updater capabilities. An
// empty group opts it back into automatic release selection.
func (s *Service) Assign(ctx context.Context, deviceID, group string) error {
	if group != "" && !validGroup(group) {
		return rolloutError("Choose Pilot, Production, or Unassigned.")
	}
	s.syncPeers(ctx)
	return s.changeRollout(ctx, func(tx *store.Tx, current pins) error {
		devices, err := s.rolloutDevices(ctx, tx, "AND d.device_id = ?", deviceID)
		if err != nil {
			return err
		}
		if len(devices) != 1 || (group != "" && devices[0].protocol != 1) {
			return rolloutError("The device has not reported support for Companion update groups.")
		}
		if pin := current[group]; pin.Tag != "" && group != "" {
			if err := s.checkDevice(ctx, tx, pin, devices[0]); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, "UPDATE companion_update_devices SET cohort = ? WHERE device_id = ?", group, deviceID)
		return err
	})
}

// SetPin pins the signed artifacts currently available for tag. Rollback
// authorizes only the transition from the group's previous pin to an older
// release. expectedTag prevents applying a decision made against a stale pin.
func (s *Service) SetPin(ctx context.Context, group, tag, expectedTag string, rollback bool) error {
	if !validGroup(group) {
		return rolloutError("Choose Pilot or Production.")
	}
	pin, err := s.releasePin(ctx, tag)
	if err != nil {
		return err
	}
	return s.changeRollout(ctx, func(tx *store.Tx, current pins) error {
		before := current[group]
		if before.Tag != expectedTag {
			return rolloutError("The group's release has changed. Refresh and try again.")
		}
		order := companionreleases.CompareVersions(pin.Version, before.Version)
		if rollback {
			if before.Tag == "" || order >= 0 {
				return rolloutError("Choose a signed release older than the group's current pin.")
			}
			pin.From = before.Version
		} else if order < 0 {
			return rolloutError("Use Roll back to pin an older release.")
		} else if tag == before.Tag && before.From == "" {
			return nil
		}
		if err := s.checkGroup(ctx, tx, group, pin); err != nil {
			return err
		}
		current[group] = pin
		return nil
	})
}

// Promote copies the tested pilot pin, including the per-profile build
// generations and manifest digests, in one transaction.
func (s *Service) Promote(ctx context.Context, pilotTag, productionTag string) error {
	return s.changeRollout(ctx, func(tx *store.Tx, current pins) error {
		pilot, production := current[Pilot], current[Production]
		if pilot.Tag != pilotTag || production.Tag != productionTag {
			return rolloutError("A group release has changed. Refresh and try again.")
		}
		if pilot.Tag == "" || pilot.From != "" || companionreleases.CompareVersions(pilot.Version, production.Version) < 0 {
			return rolloutError("Choose a forward release for Pilot before promoting.")
		}
		devices, err := s.rolloutDevices(ctx, tx, "AND d.cohort = ?", Pilot)
		if err != nil {
			return err
		}
		tested := false
		for _, device := range devices {
			if device.SeenAt.UnixMilli() >= pilot.At && s.result(ctx, tx, pilot, device) == "installed" {
				tested = true
				break
			}
		}
		if !tested {
			return rolloutError("Wait for a Pilot Companion to report the pinned version.")
		}
		if err := s.checkGroup(ctx, tx, Production, pilot); err != nil {
			return err
		}
		pilot.At = s.opts.Now().UnixMilli()
		current[Production] = pilot
		return nil
	})
}

func (s *Service) checkGroup(ctx context.Context, tx *store.Tx, group string, pin releasePin) error {
	devices, err := s.rolloutDevices(ctx, tx, "AND d.cohort = ?", group)
	if err != nil {
		return err
	}
	for _, device := range devices {
		if err := s.checkDevice(ctx, tx, pin, device); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) checkDevice(ctx context.Context, q store.Querier, pin releasePin, device RolloutDevice) error {
	if s.targetFor(ctx, q, pin, device) == nil {
		return rolloutError("The release has no compatible signed package for " + device.DeviceID + ".")
	}
	if pin.From != "" && device.Version == pin.From && !device.canRollback() {
		return rolloutError("Companion on " + device.DeviceID + " cannot install a rollback with its current installer.")
	}
	return nil
}

func (s *Service) rolloutDevices(ctx context.Context, db rolloutReader, filter string, args ...any) ([]RolloutDevice, error) {
	// Match the enrolled key as well as the device ID. Deleted devices and
	// a new enrollment reusing an ID cannot inherit a rollout assignment.
	live := s.opts.Store.Pick("COALESCE(p.is_deleted, 0) = 0 AND COALESCE(p.is_banned, 0) = 0",
		"NOT COALESCE(p.is_deleted, FALSE) AND NOT COALESCE(p.is_banned, FALSE)")
	rows, err := db.Query(ctx, `SELECT d.device_id, d.cohort, d.kind, d.version, d.platform, d.bundle, d.arch,
		d.format, d.rollout_protocol, d.failed_manifest, d.seen_at, d.identity, p.pk FROM companion_update_devices d
		JOIN peer p ON p.id = d.device_id WHERE `+live+" "+filter+" ORDER BY d.device_id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	devices := []RolloutDevice{}
	for rows.Next() {
		var d RolloutDevice
		var at int64
		var identity string
		var pk []byte
		if err := rows.Scan(&d.DeviceID, &d.Group, &d.Kind, &d.Version, &d.Platform,
			&d.bundle, &d.arch, &d.format, &d.protocol, &d.failedManifest, &at, &identity, &pk); err != nil {
			return nil, err
		}
		if identity == "" || peerKey(pk) != identity {
			continue
		}
		d.SeenAt = time.UnixMilli(at).UTC()
		d.Assignable = d.protocol == 1
		devices = append(devices, d)
	}
	return devices, rows.Err()
}

// peerKey is the hex of the device key in the console's peer table, which
// holds the signal server's key bytes or, from the console's own
// registration, the base64 text the client sent.
func peerKey(pk []byte) string {
	if len(pk) == ed25519.PublicKeySize {
		return hex.EncodeToString(pk)
	}
	if raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(pk))); err == nil && len(raw) == ed25519.PublicKeySize {
		return hex.EncodeToString(raw)
	}
	return ""
}

// syncPeers copies the server's devices into the console's device table,
// which the rollout joins: without it a Companion was listed only after
// someone opened the devices list.
func (s *Service) syncPeers(ctx context.Context) {
	if s.opts.SyncPeers != nil {
		s.opts.SyncPeers(ctx)
	}
}

// ApprovalState reads only the two rollout settings rows, with no walk over
// the devices: whether approval is required before ungrouped Companions
// update, and the tag ungrouped ones follow while it is on (the Production
// pin). Cheap enough to answer with a page load. #1239.
func (s *Service) ApprovalState(ctx context.Context) (requireApproval bool, approvedTag string, err error) {
	if s.opts.Store == nil {
		return false, "", nil
	}
	doc, err := readDoc(ctx, s.opts.Store)
	if err != nil {
		return false, "", err
	}
	return doc.RequireApproval, doc.Groups[Production].Tag, nil
}

func (s *Service) Rollout(ctx context.Context) (Rollout, error) {
	out := Rollout{Groups: []RolloutGroup{}, Devices: []RolloutDevice{}, Releases: []string{}}
	s.syncPeers(ctx)
	var doc rolloutDoc
	err := s.opts.Store.InSnapshot(ctx, func(tx *store.Tx) error {
		var err error
		doc, err = readDoc(ctx, tx)
		if err != nil {
			return err
		}
		out.Devices, err = s.rolloutDevices(ctx, tx, "AND d.cohort IN ('', 'pilot', 'production') AND (d.cohort <> '' OR d.seen_at > ?)", s.recentCutoff().UnixMilli())
		return err
	})
	if err != nil {
		return out, err
	}
	current := doc.Groups
	out.RequireApproval = doc.RequireApproval
	out.ApprovedTag = doc.Groups[Production].Tag
	groups := map[string]map[string]int{Pilot: {}, Production: {}, "": {}}
	for i := range out.Devices {
		d := &out.Devices[i]
		if group := doc.followed(d.Group); group == "" {
			d.Result = "automatic"
		} else {
			d.Result = s.result(ctx, s.opts.Store, current[group], *d)
		}
		groups[d.Group][d.Result]++
	}
	tags := map[string]bool{}
	caches := []*companionreleases.Service{s.opts.Releases}
	if official := s.opts.Releases.Updates(); official != s.opts.Releases {
		caches = append(caches, official)
	}
	for _, cache := range caches {
		for _, release := range cache.ListCached() {
			if signed, ok := cache.SignedRelease(release.Tag); ok && cache.VerifySigned(signed) &&
				rolloutVersion.MatchString(companionreleases.TagVersion(release.Tag)) {
				tags[release.Tag] = true
			}
		}
	}
	for tag := range tags {
		out.Releases = append(out.Releases, tag)
	}
	sort.Slice(out.Releases, func(i, j int) bool {
		a, b := out.Releases[i], out.Releases[j]
		order := companionreleases.CompareVersions(companionreleases.TagVersion(a), companionreleases.TagVersion(b))
		if order == 0 {
			return a < b
		}
		return order > 0
	})
	for _, group := range []string{Pilot, Production, ""} {
		pin := current[doc.followed(group)]
		rollbackTags := []string{}
		for _, tag := range out.Releases {
			if companionreleases.CompareVersions(companionreleases.TagVersion(tag), pin.Version) < 0 {
				rollbackTags = append(rollbackTags, tag)
			}
		}
		out.Groups = append(out.Groups, RolloutGroup{Name: group, Tag: pin.Tag, Version: pin.Version,
			RollbackFrom: pin.From, RollbackTags: rollbackTags, Results: groups[group]})
	}
	return out, nil
}

func digest(body []byte) string { return fmt.Sprintf("%x", sha256.Sum256(body)) }

func (s *Service) releasePin(ctx context.Context, tag string) (releasePin, error) {
	pin := releasePin{Tag: tag, Version: companionreleases.TagVersion(tag), At: s.opts.Now().UnixMilli()}
	if !rolloutVersion.MatchString(pin.Version) || len(tag) > 80 {
		return releasePin{}, rolloutError("Choose an imported signed Companion release.")
	}
	cache := s.opts.Releases.Updates()
	if signed, ok := cache.SignedRelease(tag); ok && cache.VerifySigned(signed) {
		pin.Generic = digest(signed.Manifest)
	}
	if s.opts.Generator != nil {
		releases, err := s.opts.Generator.EmbeddedUpdates(ctx, pin.Version)
		if err != nil {
			return releasePin{}, err
		}
		pin.Embedded = make(map[string]build, len(releases))
		for id, release := range releases {
			pin.Embedded[id] = build{Generation: release.Generation, Digest: digest(release.Manifest)}
		}
	}
	if pin.Generic == "" && len(pin.Embedded) == 0 {
		return releasePin{}, rolloutError("This release has no signed update packages.")
	}
	return pin, nil
}

func plainPart(value string) bool {
	return value != "" && !strings.HasPrefix(value, ".") &&
		strings.Trim(value, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._-") == ""
}

func normalArch(arch string) string {
	switch strings.ToLower(arch) {
	case "amd64", "x64", "x86_64":
		return "x86_64"
	case "arm64", "aarch64":
		return "aarch64"
	}
	return ""
}

// targetFor checks exactly the asset the installed updater would select.
// The updater verifies the package checksum again before installing it.
// It reads with q, the caller's transaction when there is one.
func (s *Service) targetFor(ctx context.Context, q store.Querier, pin releasePin, d RolloutDevice) *Update {
	var body []byte
	var file func(string) string
	var base, expected string
	switch d.Kind {
	case KindGeneric:
		cache := s.opts.Releases.Updates()
		signed, ok := cache.SignedRelease(pin.Tag)
		if !ok || pin.Generic == "" || !cache.VerifySigned(signed) {
			return nil
		}
		body, expected, base = signed.Manifest, pin.Generic, GenericPath+pin.Tag+"/"
		file = func(name string) string { return cache.ResolveAsset(pin.Tag, name) }
	case KindEmbedded:
		build, ok := pin.Embedded[d.bundle]
		if !ok || s.opts.Generator == nil {
			return nil
		}
		release, ok, err := s.opts.Generator.EmbeddedUpdateGeneration(ctx, q, d.bundle, build.Generation)
		if err != nil || !ok {
			return nil
		}
		body, expected = release.Manifest, build.Digest
		base = EmbeddedPath + d.bundle + "." + build.Generation + "/"
		file = func(name string) string { return release.Files[name] }
	default:
		return nil
	}
	var manifest struct {
		Schema         int     `json:"schema_version"`
		SKU            string  `json:"sku"`
		Kind           string  `json:"kind"`
		Generic        *bool   `json:"generic"`
		ExternalConfig *bool   `json:"external_config"`
		Version        *string `json:"version"`
		Protocol       int     `json:"rollout_protocol"`
		Assets         []struct {
			Name, Platform, Arch, Format, SHA256 string
			Size                                 int64
		}
	}
	if digest(body) != expected || json.Unmarshal(body, &manifest) != nil || manifest.Schema != 1 {
		return nil
	}
	if d.Kind == KindGeneric {
		if !companionreleases.IsSKU(manifest.SKU) || manifest.Generic == nil || !*manifest.Generic ||
			manifest.ExternalConfig == nil || *manifest.ExternalConfig {
			return nil
		}
	} else if manifest.SKU != generator.EmbeddedManifestSKU || manifest.Kind != KindEmbedded || manifest.Version == nil {
		return nil
	}
	// An older macOS binary would resume checking the latest-release URL.
	if d.Platform == "macos" && manifest.Protocol != 1 {
		return nil
	}
	for _, a := range manifest.Assets {
		if a.Platform != d.Platform || normalArch(a.Arch) != d.arch || a.Format != d.format {
			continue
		}
		version := ""
		if manifest.Version != nil {
			version = strings.TrimSpace(*manifest.Version)
		} else {
			version = versionInName(a.Name)
		}
		sum, err := hex.DecodeString(a.SHA256)
		if version != pin.Version || !plainPart(a.Name) || a.Size <= 0 || err != nil || len(sum) != sha256.Size {
			return nil
		}
		info, err := os.Stat(file(a.Name))
		if err != nil || !info.Mode().IsRegular() || info.Size() != a.Size {
			return nil
		}
		return &Update{Kind: d.Kind, Version: version, Base: base, Digest: expected}
	}
	return nil
}

func versionInName(name string) string {
	rest, ok := strings.CutPrefix(name, "NeoDesk-Companion-")
	if !ok {
		rest, _ = strings.CutPrefix(name, "NeoDesk-Support-")
	}
	for _, arch := range []string{"-x64.", "-arm64."} {
		if i := strings.LastIndex(rest, arch); i >= 0 {
			return strings.TrimSuffix(strings.TrimSuffix(rest[:i], "-macOS"), "-Linux")
		}
	}
	return ""
}

func (d RolloutDevice) canRollback() bool {
	return d.protocol == 1 && d.format != "msi"
}

func (s *Service) recentCutoff() time.Time { return s.opts.Now().Add(-RecentDays * 24 * time.Hour) }

// followed is the group whose pin the devices of group follow: Production
// for those without a group while approval is on, "" when they update by
// themselves.
func (doc rolloutDoc) followed(group string) string {
	if group == "" && doc.RequireApproval {
		return Production
	}
	return group
}

// result is how far a device that follows pin is.
func (s *Service) result(ctx context.Context, q store.Querier, pin releasePin, d RolloutDevice) string {
	switch {
	case !d.SeenAt.After(s.recentCutoff()):
		return "offline"
	case pin.Tag == "":
		return "unpinned"
	}
	target := s.targetFor(ctx, q, pin, d)
	switch {
	case target == nil:
		return "incompatible"
	case d.Version == pin.Version:
		return "installed"
	case d.failedManifest == target.Digest:
		return "failed"
	case companionreleases.CompareVersions(d.Version, pin.Version) < 0:
		return "pending"
	case d.Version != "" && d.Version == pin.From && d.canRollback():
		return "rollback_pending"
	default:
		return "ahead"
	}
}

func (s *Service) rolloutAnswer(ctx context.Context, q Query) (*Update, bool) {
	if s.opts.Store == nil || q.DeviceID == "" || len(q.Identity) != 2*ed25519.PublicKeySize {
		return nil, false
	}
	d, err := s.observe(ctx, q)
	if err != nil {
		if s.opts.Log != nil {
			s.opts.Log.Warn("Companion rollout lookup failed:", err.Error())
		}
		return nil, true
	}
	doc, err := readDoc(ctx, s.opts.Store)
	if err != nil {
		return nil, true
	}
	group := doc.followed(d.Group)
	if group == "" {
		return nil, false
	}
	pin := doc.Groups[group]
	if pin.Tag == "" {
		return nil, true
	}
	order := companionreleases.CompareVersions(pin.Version, q.Version)
	rollback := order < 0 && q.Version == pin.From && d.canRollback()
	if order <= 0 && !rollback {
		return nil, true
	}
	target := s.targetFor(ctx, s.opts.Store, pin, d)
	if target != nil {
		target.Rollback = rollback
		target.From = q.Version
	}
	return target, true
}

func (s *Service) observe(ctx context.Context, q Query) (RolloutDevice, error) {
	d := RolloutDevice{DeviceID: q.DeviceID, Kind: q.Kind, Version: truncate(q.Version, 64),
		bundle: truncate(q.Bundle, 128), Platform: q.Platform, arch: normalArch(q.Arch), format: q.Format}
	switch {
	case q.Kind == KindGeneric && q.Platform == "windows" && (q.Format == "exe" || q.Format == "msi"),
		q.Kind == KindGeneric && q.Platform == "macos" && q.Format == "dmg",
		q.Kind == KindEmbedded && (q.Platform == "windows" || q.Platform == "macos") && q.Format == "portable":
		if q.Protocol == 1 && d.arch != "" {
			d.protocol = 1
		}
	}
	now := s.opts.Now().UnixMilli()
	refresh := now - time.Minute.Milliseconds()
	if d.protocol == 1 {
		failure := ""
		if len(q.FailedManifest) == 2*sha256.Size {
			if _, err := hex.DecodeString(q.FailedManifest); err == nil {
				failure = q.FailedManifest
			}
		}
		err := s.opts.Store.QueryRow(ctx, `SELECT cohort FROM companion_update_devices WHERE device_id = ? AND identity = ?
			AND kind = ? AND bundle = ? AND version = ? AND platform = ? AND arch = ? AND format = ?
			AND rollout_protocol = 1 AND failed_manifest = ? AND seen_at > ?`, d.DeviceID, q.Identity, d.Kind, d.bundle, d.Version,
			d.Platform, d.arch, d.format, failure, refresh).Scan(&d.Group)
		if !errors.Is(err, sql.ErrNoRows) {
			return d, err
		}
		// The API opened the heartbeat with the key of the signal server's
		// device, so the identity is current even when the console's copy
		// of the device is missing or older. A new key clears the group.
		_, err = s.opts.Store.Exec(ctx, `INSERT INTO companion_update_devices
			(device_id, identity, kind, bundle, version, platform, arch, format, rollout_protocol, failed_manifest, seen_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
			ON CONFLICT (device_id) DO UPDATE SET
			cohort = CASE WHEN companion_update_devices.identity = excluded.identity THEN companion_update_devices.cohort ELSE '' END,
			identity = excluded.identity, kind = excluded.kind, bundle = excluded.bundle, version = excluded.version,
			platform = excluded.platform, arch = excluded.arch, format = excluded.format, rollout_protocol = 1,
			failed_manifest = excluded.failed_manifest, seen_at = excluded.seen_at`,
			d.DeviceID, q.Identity, d.Kind, d.bundle, d.Version, d.Platform, d.arch, d.format, failure, now)
		if err != nil {
			return d, err
		}
		err = s.opts.Store.QueryRow(ctx, "SELECT cohort FROM companion_update_devices WHERE device_id = ? AND identity = ?",
			d.DeviceID, q.Identity).Scan(&d.Group)
		return d, err
	}

	// Older Windows versions still take sealed upgrade hints. Keep the
	// assignment and installer after downgrading, and write only for an
	// enrollment that has reported rollout support before.
	var knownKind, knownBundle, knownVersion string
	var protocol int
	var seen int64
	err := s.opts.Store.QueryRow(ctx, `SELECT cohort, platform, arch, format, kind, bundle, version, rollout_protocol, seen_at
		FROM companion_update_devices WHERE device_id = ? AND identity = ?`, d.DeviceID, q.Identity).
		Scan(&d.Group, &d.Platform, &d.arch, &d.format, &knownKind, &knownBundle, &knownVersion, &protocol, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	if knownKind != d.Kind || knownBundle != d.bundle {
		d.Platform = ""
		return d, nil
	}
	if knownVersion != d.Version || protocol != 0 || seen <= refresh {
		_, err = s.opts.Store.Exec(ctx, `UPDATE companion_update_devices
			SET version = ?, seen_at = ?, rollout_protocol = 0, failed_manifest = ''
			WHERE device_id = ? AND identity = ? AND kind = ? AND bundle = ?`,
			d.Version, now, d.DeviceID, q.Identity, d.Kind, d.bundle)
	}
	return d, err
}
