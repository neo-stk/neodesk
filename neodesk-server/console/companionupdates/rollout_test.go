package companionupdates

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/generator"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

func TestCompanionRolloutPinsPromotesAndRollsBack(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		// Pins, assignments and promotions must do with their transaction
		storetest.OneConnection(t, db)
		ctx := context.Background()
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		conflict := func(err error) {
			t.Helper()
			if !errors.Is(err, ErrRollout) {
				t.Fatalf("want rollout conflict, got %v", err)
			}
		}
		_, key, err := ed25519.GenerateKey(nil)
		must(err)
		data, artifacts := t.TempDir(), t.TempDir()
		gen := generator.New(generator.Options{DB: db, DataDir: data, ArtifactDir: artifacts, Embedded: true,
			Env: func() []string {
				return []string{"NEODESK_CUSTOM_CLIENT_SIGNING_SEED=" + base64.StdEncoding.EncodeToString(key.Seed())}
			}})
		bundleID := "profile-1"
		older, newer := "0.0.14", "0.0.15"
		oldHash, newHash := strings.Repeat("a", 48), strings.Repeat("b", 48)
		_, err = gen.CreateBundle(ctx, generator.NewBundle{BundleID: bundleID, Slug: bundleID,
			Name: bundleID, Branding: "{}", BrandingHash: newHash, ProductType: generator.ProductCompanion})
		must(err)
		signedGeneration := func(version, generation string) []byte {
			t.Helper()
			artifact := "signed package " + version
			name := generation + ".zip"
			manifest, err := json.Marshal(generator.EmbeddedManifest{SchemaVersion: 1, SKU: generator.EmbeddedManifestSKU,
				Kind: KindEmbedded, Version: version, Bundle: bundleID, Generation: generation,
				Assets: []generator.ManifestAsset{{Name: name, Platform: "windows", Arch: "x64", Format: "portable",
					SHA256: digest([]byte(artifact)), Size: int64(len(artifact))}}})
			must(err)
			dir := filepath.Join(artifacts, "companion-updates", generation)
			write(t, filepath.Join(artifacts, name), artifact)
			write(t, filepath.Join(dir, manifestName), string(manifest))
			write(t, filepath.Join(dir, signatureName), base64.StdEncoding.EncodeToString(ed25519.Sign(key, manifest)))
			return manifest
		}
		oldBody := signedGeneration(older, oldHash)
		newBody := signedGeneration(newer, newHash)
		c := &clock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
		opts := Options{Store: db, Generator: gen, Releases: companionreleases.New(companionreleases.Options{DataDir: data}),
			Now: c.Now, DataDir: data}
		s := New(opts)
		legacy := "companion-v0.0.16"
		release(t, s.Releases(), legacy, true)
		pt := func(version string) string { return "companion-v" + version }
		device := func(id string) Query {
			t.Helper()
			pub, _, err := ed25519.GenerateKey(nil)
			must(err)
			_, err = db.Exec(ctx, "INSERT INTO peer (id, pk) VALUES (?, ?)", id, []byte(pub))
			must(err)
			return Query{DeviceID: id, Identity: hex.EncodeToString(pub), Kind: KindEmbedded, Bundle: bundleID,
				Platform: "windows", Arch: "x86_64", Format: "portable", Version: older, Protocol: 1}
		}
		pilot, production := device("pilot-1"), device("production-1")
		if got := s.Answer(ctx, pilot); got == nil || got.Version != newer || got.Digest != "" {
			t.Fatalf("unassigned embedded update = %+v", got)
		}
		s.Answer(ctx, production)
		must(s.Assign(ctx, pilot.DeviceID, Pilot))
		must(s.Assign(ctx, production.DeviceID, Production))
		if got := s.Answer(ctx, pilot); got != nil {
			t.Fatalf("unpinned Pilot gets an update: %+v", got)
		}
		conflict(s.SetPin(ctx, Pilot, legacy, "", false))
		must(s.SetPin(ctx, Pilot, pt(newer), "", false))
		got := s.Answer(ctx, pilot)
		if got == nil || got.Version != newer || got.Digest != digest(newBody) || got.Rollback {
			t.Fatalf("Pilot target = %+v", got)
		}
		if got := s.Answer(ctx, production); got != nil {
			t.Fatalf("Production received the Pilot target: %+v", got)
		}
		conflict(s.Promote(ctx, pt(newer), ""))
		pilot.FailedManifest = got.Digest
		s.Answer(ctx, pilot)
		state, err := s.Rollout(ctx)
		must(err)
		if state.Groups[0].Results["failed"] != 1 {
			t.Fatalf("pilot results: %+v", state.Groups[0].Results)
		}
		c.now = c.now.Add(time.Second)
		pilot.Version, pilot.FailedManifest = newer, ""
		s.Answer(ctx, pilot)
		must(s.Promote(ctx, pt(newer), ""))
		if got := s.Answer(ctx, production); got == nil || got.Version != newer || got.Digest != digest(newBody) {
			t.Fatalf("Production did not receive the tested build: %+v", got)
		}
		conflict(s.SetPin(ctx, Production, pt(older), pt(newer), false))
		conflict(s.SetPin(ctx, Production, pt(older), "", true))
		production.Version = newer
		s.Answer(ctx, production)
		must(s.SetPin(ctx, Production, pt(older), pt(newer), true))
		s = New(opts)
		got = s.Answer(ctx, production)
		if got == nil || !got.Rollback || got.From != newer || got.Version != older ||
			got.Digest != digest(oldBody) || got.Base != EmbeddedPath+bundleID+"."+oldHash+"/" {
			t.Fatalf("persisted rollback = %+v", got)
		}
		path := got.Base + manifestName
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != string(oldBody) {
			t.Fatalf("rollback manifest HTTP %d: %s", rec.Code, rec.Body.String())
		}
		production.Version = "0.0.16"
		if got := s.Answer(ctx, production); got != nil {
			t.Fatalf("rollback authorizes an unrelated version: %+v", got)
		}
		production.Version = older
		production.Protocol = 0
		if got := s.Answer(ctx, production); got != nil {
			t.Fatalf("a rolled-back Companion remains pinned: %+v", got)
		}
		must(s.Assign(ctx, production.DeviceID, ""))
		if got := s.Answer(ctx, production); got == nil || got.Version != newer || got.Rollback {
			t.Fatalf("unassign did not restore automatic selection: %+v", got)
		}
		replacementKey, _, err := ed25519.GenerateKey(nil)
		must(err)
		_, err = db.Exec(ctx, "UPDATE peer SET pk = ? WHERE id = ?", []byte(replacementKey), pilot.DeviceID)
		must(err)
		pilot.Identity, pilot.Version = hex.EncodeToString(replacementKey), older
		if got := s.Answer(ctx, pilot); got == nil || got.Digest != "" {
			t.Fatalf("a new enrollment inherited the old Pilot pin: %+v", got)
		}
	})
}

// A server that imported Companion releases but has no rollout set up,
// which is every upgraded and every fresh one, gives a Companion that
// reports the rollout protocol the newest release (#640). The signal
// server verified the heartbeat's key, so a device the console has not
// copied into its own table yet is recorded too and can be assigned once
// the console lists it.
func TestCompanionRolloutFirstRun(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		artifacts := t.TempDir()
		gen := generator.New(generator.Options{DB: db, DataDir: t.TempDir(), ArtifactDir: artifacts, Embedded: true})
		embeddedProfile(t, gen, artifacts, "prof1", "0.0.91")
		data := t.TempDir()
		c := &clock{now: time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC)}
		s := New(Options{Store: db, Generator: gen, Releases: companionreleases.New(companionreleases.Options{DataDir: data}),
			DataDir: data, Now: c.Now})
		release(t, s.Releases(), "companion-v0.0.91", true)
		key := func() string {
			t.Helper()
			pub, _, err := ed25519.GenerateKey(nil)
			if err != nil {
				t.Fatal(err)
			}
			return hex.EncodeToString(pub)
		}
		queries := map[string]Query{
			"windows msi": {DeviceID: "win-msi", Kind: KindGeneric, Platform: "windows", Arch: "x86_64", Format: "msi"},
			"windows exe": {DeviceID: "win-exe", Kind: KindGeneric, Platform: "windows", Arch: "x86_64", Format: "exe"},
			"macos":       {DeviceID: "mac", Kind: KindGeneric, Platform: "macos", Arch: "aarch64", Format: "dmg"},
			"embedded":    {DeviceID: "emb", Kind: KindEmbedded, Bundle: "prof1", Platform: "windows", Arch: "x86_64", Format: "portable"},
		}
		for name, q := range queries {
			q.Identity, q.Version, q.Protocol = key(), "0.0.15", 1
			// Twice: the second heartbeat takes the recorded row.
			for range 2 {
				got := s.Answer(ctx, q)
				if got == nil || got.Version != "0.0.91" || got.Kind != q.Kind || got.Digest != "" || got.Rollback {
					t.Fatalf("%s: first-run answer = %+v", name, got)
				}
			}
			old := q
			old.Protocol, old.DeviceID = 0, q.DeviceID+"-old"
			if got := s.Answer(ctx, old); got == nil || got.Version != "0.0.91" {
				t.Fatalf("%s before the rollout protocol: %+v", name, got)
			}
			queries[name] = q
		}

		// Once the console lists the device it can join a group, and a
		// group nobody pinned holds its Companions.
		q := queries["windows exe"]
		state, err := s.Rollout(ctx)
		if err != nil || len(state.Devices) != 0 {
			t.Fatalf("devices the console has not copied are listed: %+v, %v", state.Devices, err)
		}
		pk, _ := hex.DecodeString(q.Identity)
		if _, err := db.Exec(ctx, "INSERT INTO peer (id, pk) VALUES (?, ?)", q.DeviceID, pk); err != nil {
			t.Fatal(err)
		}
		// The console's own registration keeps the key as the client's
		// base64 text.
		mac := queries["macos"]
		pk, _ = hex.DecodeString(mac.Identity)
		if _, err := db.Exec(ctx, "INSERT INTO peer (id, pk) VALUES (?, ?)", mac.DeviceID, base64.StdEncoding.EncodeToString(pk)); err != nil {
			t.Fatal(err)
		}
		// Another key under the device's ID is a new enrollment.
		emb := queries["embedded"]
		if _, err := db.Exec(ctx, "INSERT INTO peer (id, pk) VALUES (?, ?)", emb.DeviceID, []byte(strings.Repeat("k", 32))); err != nil {
			t.Fatal(err)
		}
		state, err = s.Rollout(ctx)
		if err != nil || len(state.Devices) != 2 || state.Devices[0].DeviceID != mac.DeviceID ||
			state.Devices[1].DeviceID != q.DeviceID || !state.Devices[0].Assignable || !state.Devices[1].Assignable {
			t.Fatalf("copied devices: %+v, %v", state.Devices, err)
		}
		if err := s.Assign(ctx, emb.DeviceID, Pilot); !errors.Is(err, ErrRollout) {
			t.Fatalf("a device under another key was assigned: %v", err)
		}
		if err := s.Assign(ctx, mac.DeviceID, Pilot); err != nil {
			t.Fatal(err)
		}
		if err := s.Assign(ctx, q.DeviceID, Pilot); err != nil {
			t.Fatal(err)
		}
		if got := s.Answer(ctx, q); got != nil {
			t.Fatalf("unpinned Pilot: %+v", got)
		}
		if err := s.Assign(ctx, q.DeviceID, ""); err != nil {
			t.Fatal(err)
		}
		if got := s.Answer(ctx, q); got == nil || got.Version != "0.0.91" {
			t.Fatalf("unassigned again: %+v", got)
		}
	})
}

// A Companion is on the Rollout page once it sent a heartbeat, without
// anyone opening the devices list first: the rollout copies the server's
// devices into the console's device table before it reads it. Before,
// the page listed only devices that copy had already brought over (#657).
func TestCompanionRolloutListsDevicesTheConsoleHasNotCopied(t *testing.T) {
	db := storetest.Migrated(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, `CREATE TABLE peers (id TEXT PRIMARY KEY, uuid TEXT DEFAULT '', pk BLOB, ip TEXT DEFAULT '',
		user TEXT DEFAULT '', hostname TEXT DEFAULT '', os TEXT DEFAULT '', version TEXT DEFAULT '', status TEXT DEFAULT 'OFFLINE',
		last_online TEXT, created_at TEXT, banned INTEGER DEFAULT 0, banned_at TEXT, ban_reason TEXT DEFAULT '',
		soft_deleted INTEGER DEFAULT 0, tags TEXT DEFAULT '')`); err != nil {
		t.Fatal(err)
	}
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	// The signal server knows the device; the console's copy doesn't yet
	if _, err := db.Exec(ctx, `INSERT INTO peers (id, pk, status, created_at) VALUES ('fresh-pc', ?, 'ONLINE', '2026-12-03 03:00:00')`, []byte(pub)); err != nil {
		t.Fatal(err)
	}
	groups := devicegroups.New(devicegroups.Options{DB: db, Access: access.New(db, nil, access.Options{})})
	data := t.TempDir()
	c := &clock{now: time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC)}
	s := New(Options{Store: db, Releases: companionreleases.New(companionreleases.Options{DataDir: data}),
		DataDir: data, Now: c.Now, SyncPeers: groups.SyncServerPeers})
	release(t, s.Releases(), "companion-v0.0.91", true)
	q := Query{DeviceID: "fresh-pc", Kind: KindGeneric, Platform: "windows", Arch: "x86_64", Format: "msi",
		Identity: hex.EncodeToString(pub), Version: "0.0.15", Protocol: 1}
	if got := s.Answer(ctx, q); got == nil || got.Version != "0.0.91" {
		t.Fatalf("heartbeat answer: %+v", got)
	}
	state, err := s.Rollout(ctx)
	if err != nil || len(state.Devices) != 1 || state.Devices[0].DeviceID != q.DeviceID || !state.Devices[0].Assignable {
		t.Fatalf("Rollout before anyone opened the devices list: %+v, %v", state.Devices, err)
	}
	if err := s.Assign(ctx, q.DeviceID, Pilot); err != nil {
		t.Fatalf("assign to Pilot: %v", err)
	}
}
