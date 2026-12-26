package companionupdates

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
	"github.com/neodeskapp/neodesk/neodesk-server/console/generator"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// With approval on, an ungrouped device follows the Production pin instead
// of updating itself. It waits while nothing is approved; turning approval
// on pins Production to the newest imported release, and the device is then
// offered it. Turning approval off restores automatic updating.
func TestApprovalGatesUngroupedDevices(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		storetest.OneConnection(t, db)
		ctx := context.Background()
		_, key, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		data, artifacts := t.TempDir(), t.TempDir()
		gen := generator.New(generator.Options{DB: db, DataDir: data, ArtifactDir: artifacts, Embedded: true,
			Env: func() []string {
				return []string{"NEODESK_CUSTOM_CLIENT_SIGNING_SEED=" + base64.StdEncoding.EncodeToString(key.Seed())}
			}})
		bundleID := "profile-1"
		version, hash := "0.0.16", "cccccccccccccccccccccccccccccccccccccccccccccccc"
		if _, err := gen.CreateBundle(ctx, generator.NewBundle{BundleID: bundleID, Slug: bundleID,
			Name: bundleID, Branding: "{}", BrandingHash: hash, ProductType: generator.ProductCompanion}); err != nil {
			t.Fatal(err)
		}
		artifact, name := "signed package "+version, hash+".zip"
		manifest, err := json.Marshal(generator.EmbeddedManifest{SchemaVersion: 1, SKU: generator.EmbeddedManifestSKU,
			Kind: KindEmbedded, Version: version, Bundle: bundleID, Generation: hash,
			Assets: []generator.ManifestAsset{{Name: name, Platform: "windows", Arch: "x64", Format: "portable",
				SHA256: digest([]byte(artifact)), Size: int64(len(artifact))}}})
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(artifacts, "companion-updates", hash)
		write(t, filepath.Join(artifacts, name), artifact)
		write(t, filepath.Join(dir, manifestName), string(manifest))
		write(t, filepath.Join(dir, signatureName), base64.StdEncoding.EncodeToString(ed25519.Sign(key, manifest)))

		c := &clock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
		s := New(Options{Store: db, Generator: gen, DataDir: data, Now: c.Now,
			Releases: companionreleases.New(companionreleases.Options{DataDir: data})})

		devPub, _, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		q := Query{DeviceID: "pc", Identity: hex.EncodeToString(devPub), Kind: KindEmbedded, Bundle: bundleID,
			Platform: "windows", Arch: "x86_64", Format: "portable", Version: "0.0.14", Protocol: 1}

		// Approval on with nothing imported: the device waits (no automatic
		// update either).
		if err := s.SetApproval(ctx, true); err != nil {
			t.Fatal(err)
		}
		if got := s.Answer(ctx, q); got != nil {
			t.Fatalf("ungrouped device offered an update with nothing approved: %+v", got)
		}
		// The device is known to the server, so the update groups list it
		if _, err := db.Exec(ctx, "INSERT INTO peer (id, pk) VALUES (?, ?)", q.DeviceID, []byte(devPub)); err != nil {
			t.Fatal(err)
		}
		shown := func(result, tag string) {
			t.Helper()
			state, err := s.Rollout(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(state.Devices) != 1 || state.Devices[0].Result != result {
				t.Fatalf("devices %+v, want one with the result %s", state.Devices, result)
			}
			if group := state.Groups[2]; group.Name != "" || group.Tag != tag || group.Results[result] != 1 {
				t.Fatalf("devices without a group: %+v, want tag %q and one %s", group, tag, result)
			}
		}
		shown("unpinned", "")

		// A newer release is imported, but it is not approved yet: still waits.
		release(t, s.Releases(), "companion-v"+version, true)
		if got := s.Answer(ctx, q); got != nil {
			t.Fatalf("approval on but unapproved release offered: %+v", got)
		}

		// Turning approval on pins Production to the newest release; the
		// device is offered it, bound to the manifest digest.
		if err := s.SetApproval(ctx, true); err != nil {
			t.Fatal(err)
		}
		got := s.Answer(ctx, q)
		if got == nil || got.Version != version || got.Digest != digest(manifest) {
			t.Fatalf("approved update not offered: %+v", got)
		}
		shown("pending", "companion-v"+version)
		state, err := s.Rollout(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !state.RequireApproval || state.ApprovedTag != "companion-v"+version {
			t.Fatalf("rollout approval state: require=%v approved=%q", state.RequireApproval, state.ApprovedTag)
		}

		// Turning approval off restores automatic updating: the newest
		// embedded build is offered without a pin digest.
		if err := s.SetApproval(ctx, false); err != nil {
			t.Fatal(err)
		}
		got = s.Answer(ctx, q)
		if got == nil || got.Version != version || got.Digest != "" {
			t.Fatalf("automatic update after approval off: %+v", got)
		}
		shown("automatic", "")
		if state, err := s.Rollout(ctx); err != nil || state.RequireApproval {
			t.Fatalf("approval still on after toggling off: %+v, %v", state.RequireApproval, err)
		}
	})
}

// With approval on and a release pinned, a newer release arriving on its own
// (an automatic import, no admin action) does not move the pin: ungrouped
// devices stay on the approved release, and the page shows the newer one
// waiting (its tag is the newest imported, but the approved tag stays the
// old one). Turning approval off lets the device take the newest. neodesk#1239.
func TestApprovalHoldsPinOnAutoImport(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		_, key, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		data, artifacts := t.TempDir(), t.TempDir()
		gen := generator.New(generator.Options{DB: db, DataDir: data, ArtifactDir: artifacts, Embedded: true,
			Env: func() []string {
				return []string{"NEODESK_CUSTOM_CLIENT_SIGNING_SEED=" + base64.StdEncoding.EncodeToString(key.Seed())}
			}})
		bundleID := "profile-1"
		oldVer, newVer := "0.0.16", "0.0.17"
		oldGen, newGen := strings.Repeat("a", 48), strings.Repeat("b", 48)
		// The bundle's active build is the newest (0.0.17), so the automatic
		// update would take it; the pin is what holds a device back.
		if _, err := gen.CreateBundle(ctx, generator.NewBundle{BundleID: bundleID, Slug: bundleID,
			Name: bundleID, Branding: "{}", BrandingHash: newGen, ProductType: generator.ProductCompanion}); err != nil {
			t.Fatal(err)
		}
		embedded := func(version, generation string) []byte {
			t.Helper()
			artifact, name := "signed package "+version, generation+".zip"
			manifest, err := json.Marshal(generator.EmbeddedManifest{SchemaVersion: 1, SKU: generator.EmbeddedManifestSKU,
				Kind: KindEmbedded, Version: version, Bundle: bundleID, Generation: generation,
				Assets: []generator.ManifestAsset{{Name: name, Platform: "windows", Arch: "x64", Format: "portable",
					SHA256: digest([]byte(artifact)), Size: int64(len(artifact))}}})
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(artifacts, "companion-updates", generation)
			write(t, filepath.Join(artifacts, name), artifact)
			write(t, filepath.Join(dir, manifestName), string(manifest))
			write(t, filepath.Join(dir, signatureName), base64.StdEncoding.EncodeToString(ed25519.Sign(key, manifest)))
			return manifest
		}
		manifestOld := embedded(oldVer, oldGen)
		embedded(newVer, newGen)

		c := &clock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
		s := New(Options{Store: db, Generator: gen, DataDir: data, Now: c.Now,
			Releases: companionreleases.New(companionreleases.Options{DataDir: data})})

		devPub, _, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		q := Query{DeviceID: "pc", Identity: hex.EncodeToString(devPub), Kind: KindEmbedded, Bundle: bundleID,
			Platform: "windows", Arch: "x86_64", Format: "portable", Version: "0.0.14", Protocol: 1}

		// Only the older release is imported; approving pins Production to it.
		release(t, s.Releases(), "companion-v"+oldVer, true)
		if err := s.SetApproval(ctx, true); err != nil {
			t.Fatal(err)
		}
		if got := s.Answer(ctx, q); got == nil || got.Version != oldVer || got.Digest != digest(manifestOld) {
			t.Fatalf("device not on the approved release: %+v", got)
		}

		// The newer release arrives on its own. No admin action moves the pin.
		release(t, s.Releases(), "companion-v"+newVer, true)
		if got := s.Answer(ctx, q); got == nil || got.Version != oldVer || got.Digest != digest(manifestOld) {
			t.Fatalf("auto-import moved an approved device off the pin: %+v", got)
		}
		state, err := s.Rollout(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !state.RequireApproval || state.ApprovedTag != "companion-v"+oldVer {
			t.Fatalf("approved tag moved on auto-import: require=%v approved=%q", state.RequireApproval, state.ApprovedTag)
		}
		// The page learns the newer one waits: it is the newest imported, above
		// the approved tag.
		if signed, ok := s.Releases().Updates().LatestSigned(); !ok || signed.Tag != "companion-v"+newVer {
			t.Fatalf("newest imported = %q, want companion-v%s to show as waiting", signed.Tag, newVer)
		}

		// Nor does turning approval off and on again.
		for _, on := range []bool{false, true} {
			if err := s.SetApproval(ctx, on); err != nil {
				t.Fatal(err)
			}
		}
		if state, err := s.Rollout(ctx); err != nil || state.ApprovedTag != "companion-v"+oldVer {
			t.Fatalf("turning approval on moved the pinned release to %q (%v)", state.ApprovedTag, err)
		}

		// Approval off: the device is free to take the newest build.
		if err := s.SetApproval(ctx, false); err != nil {
			t.Fatal(err)
		}
		if got := s.Answer(ctx, q); got == nil || got.Version != newVer || got.Digest != "" {
			t.Fatalf("device did not take the newest after approval off: %+v", got)
		}
	})
}

// Approval lives in its own settings row, so the rollout row keeps the bare
// map of group pins a 4.3.1 server reads. If approval shared that row, going
// back to 4.3.1 would fail to decode the pins and stop every Companion
// update. neodesk#1239.
func TestApprovalKeepsOldPinRowShape(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		_, key, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		data, artifacts := t.TempDir(), t.TempDir()
		gen := generator.New(generator.Options{DB: db, DataDir: data, ArtifactDir: artifacts, Embedded: true,
			Env: func() []string {
				return []string{"NEODESK_CUSTOM_CLIENT_SIGNING_SEED=" + base64.StdEncoding.EncodeToString(key.Seed())}
			}})
		bundleID, version, generation := "profile-1", "0.0.16", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		if _, err := gen.CreateBundle(ctx, generator.NewBundle{BundleID: bundleID, Slug: bundleID,
			Name: bundleID, Branding: "{}", BrandingHash: "h", ProductType: generator.ProductCompanion}); err != nil {
			t.Fatal(err)
		}
		artifact, name := "signed package", generation+".zip"
		manifest, err := json.Marshal(generator.EmbeddedManifest{SchemaVersion: 1, SKU: generator.EmbeddedManifestSKU,
			Kind: KindEmbedded, Version: version, Bundle: bundleID, Generation: generation,
			Assets: []generator.ManifestAsset{{Name: name, Platform: "windows", Arch: "x64", Format: "portable",
				SHA256: digest([]byte(artifact)), Size: int64(len(artifact))}}})
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(artifacts, "companion-updates", generation)
		write(t, filepath.Join(artifacts, name), artifact)
		write(t, filepath.Join(dir, manifestName), string(manifest))
		write(t, filepath.Join(dir, signatureName), base64.StdEncoding.EncodeToString(ed25519.Sign(key, manifest)))

		c := &clock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
		s := New(Options{Store: db, Generator: gen, DataDir: data, Now: c.Now,
			Releases: companionreleases.New(companionreleases.Options{DataDir: data})})
		release(t, s.Releases(), "companion-v"+version, true)
		if err := s.SetApproval(ctx, true); err != nil {
			t.Fatal(err)
		}

		// What a 4.3.1 server reads: the rollout row decodes straight into a
		// map of group -> pin, with the pin intact.
		var raw string
		if err := db.QueryRow(ctx, "SELECT value FROM settings WHERE key = ?", rolloutKey).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var legacy map[string]releasePin
		if err := json.Unmarshal([]byte(raw), &legacy); err != nil {
			t.Fatalf("4.3.1 cannot decode the rollout row %q: %v", raw, err)
		}
		if pin, ok := legacy[Production]; !ok || pin.Tag != "companion-v"+version {
			t.Fatalf("rollout row lost the Production pin: %q", raw)
		}
		if strings.Contains(raw, "require_approval") {
			t.Fatalf("approval leaked into the rollout row: %q", raw)
		}

		// The approval switch is in its own row.
		var approval string
		if err := db.QueryRow(ctx, "SELECT value FROM settings WHERE key = ?", approvalKey).Scan(&approval); err != nil {
			t.Fatal(err)
		}
		if approval != "true" {
			t.Fatalf("approval row = %q, want true", approval)
		}
	})
}
