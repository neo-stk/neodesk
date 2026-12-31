package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// An installed Companion learns of its update only in the sealed answer
// to its verified heartbeat, with what it said about itself handed to the
// console; a plain heartbeat that names a kind gets nothing.
func TestCompanionUpdateOnlyInTheSealedHeartbeat(t *testing.T) {
	srv, deviceID, deviceUUID, priv, responsePub, responsePriv := newConnectionModeFixture(t)
	var asked []CompanionUpdateQuery
	srv.SetCompanionUpdates(func(_ context.Context, q CompanionUpdateQuery) *CompanionUpdate {
		asked = append(asked, q)
		if q.Version == "0.0.15" {
			return nil
		}
		return &CompanionUpdate{Kind: q.Kind, Version: "0.0.15", Base: "/api/companion-update/embedded/" + q.Bundle + "/"}
	})
	identity := func(version string) map[string]any {
		body := desktopIdentity(deviceID, deviceUUID, "normal")
		body["product_sku"] = "neodesk-companion"
		body["companion_kind"] = "embedded"
		body["companion_version"] = version
		body["companion_bundle"] = " prof1 "
		return body
	}

	raw, _ := json.Marshal(identity("0.0.14"))
	req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", bytes.NewReader(raw))
	req.RemoteAddr = "198.51.100.10:1234"
	rec := httptest.NewRecorder()
	srv.handleClientHeartbeat(rec, req)
	if bytes.Contains(rec.Body.Bytes(), []byte("companion_update")) || len(asked) != 0 {
		t.Fatalf("the plain answer carries an update (%d asks): %s", len(asked), rec.Body.String())
	}

	sealed := openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID,
		sealClientHeartbeat(t, srv, deviceID, priv, 1, identity("0.0.14"), responsePub)), responsePriv)
	got, _ := json.Marshal(sealed["companion_update"])
	if string(got) != `{"base":"/api/companion-update/embedded/prof1/","kind":"embedded","version":"0.0.15"}` {
		t.Fatalf("sealed companion_update: %s", got)
	}
	if len(asked) != 1 || asked[0] != (CompanionUpdateQuery{DeviceID: deviceID, Kind: "embedded", Version: "0.0.14", Bundle: "prof1",
		Identity: hex.EncodeToString(priv.Public().(ed25519.PublicKey))}) {
		t.Fatalf("asked %+v", asked)
	}

	// Up to date: no update in the answer
	sealed = openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID,
		sealClientHeartbeat(t, srv, deviceID, priv, 2, identity("0.0.15"), responsePub)), responsePriv)
	if _, has := sealed["companion_update"]; has {
		t.Errorf("an up-to-date Companion is offered %v", sealed["companion_update"])
	}

	// Desktop names no kind and is never asked about
	before := len(asked)
	sealed = openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID,
		sealClientHeartbeat(t, srv, deviceID, priv, 3, desktopIdentity(deviceID, deviceUUID, "normal"), responsePub)), responsePriv)
	if _, has := sealed["companion_update"]; has || len(asked) != before {
		t.Errorf("a heartbeat without a kind: %v, %d asks", sealed["companion_update"], len(asked)-before)
	}

	// Without the console nobody answers
	srv.SetCompanionUpdates(nil)
	sealed = openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID,
		sealClientHeartbeat(t, srv, deviceID, priv, 4, identity("0.0.14"), responsePub)), responsePriv)
	if _, has := sealed["companion_update"]; has {
		t.Errorf("an update without the console: %v", sealed["companion_update"])
	}
}

func TestCompanionRootUpdateCheckSealsOnlyTheDecision(t *testing.T) {
	srv, deviceID, deviceUUID, priv, responsePub, responsePriv := newConnectionModeFixture(t)
	var asked CompanionUpdateQuery
	srv.SetCompanionUpdates(func(_ context.Context, q CompanionUpdateQuery) *CompanionUpdate {
		asked = q
		return &CompanionUpdate{Kind: "generic", Version: "0.0.14", Base: "/api/companion-update/generic/companion-v0.0.14/",
			Rollback: true, From: q.Version, Digest: "digest"}
	})
	body := desktopIdentity(deviceID, deviceUUID, "normal")
	body["companion_update_check"] = true
	body["companion_kind"] = "generic"
	body["companion_version"] = "0.0.15"
	body["companion_platform"] = "macos"
	body["companion_arch"] = "aarch64"
	body["companion_format"] = "dmg"
	body["companion_rollout_protocol"] = 1
	outer := postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, priv, 1, body, responsePub))
	payload := openSealedHeartbeat(t, srv, outer, responsePriv)
	update, ok := payload["companion_update"].(map[string]any)
	if !ok || update["rollback"] != true || update["from"] != "0.0.15" || update["manifest_sha256"] != "digest" ||
		len(payload) != 2 || payload["companion_update_check"] != true {
		t.Fatalf("unexpected root decision: %+v", payload)
	}
	if asked.Platform != "macos" || asked.Arch != "aarch64" || asked.Protocol != 1 || asked.Format != "dmg" {
		t.Fatalf("unexpected root update query: %+v", asked)
	}
}

// The organization's update policy reaches its apps: Desktop gets it in
// its strategy, the Companion, which gets no other strategy options, a
// strategy of only these. Development builds and settings the policy
// doesn't set are left out.
func TestUpdatePolicyReachesTheApps(t *testing.T) {
	srv, deviceID, deviceUUID, priv, responsePub, responsePriv := newConnectionModeFixture(t)
	if err := srv.db.CreateOrganization(&db.Organization{ID: "org-up", Name: "Org Up", Slug: "org-up"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-up", DeviceID: deviceID}); err != nil {
		t.Fatal(err)
	}
	seq := uint64(0)
	strategyOf := func(identity map[string]any) map[string]any {
		seq++
		sealed := openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID,
			sealClientHeartbeat(t, srv, deviceID, priv, seq, identity, responsePub)), responsePriv)
		strategy, _ := sealed["strategy"].(map[string]any)
		options, _ := strategy["config_options"].(map[string]any)
		return options
	}
	companion := desktopIdentity(deviceID, deviceUUID, "normal")
	companion["product_sku"] = "neodesk-companion"

	if got := strategyOf(companion); got != nil {
		t.Fatalf("a Companion without an update policy gets a strategy: %v", got)
	}
	if err := srv.db.SetOrgSetting("org-up", "policy_update", `{"auto_update":false,"channel":"beta"}`); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"allow-auto-update": "N", "update-channel": "beta"}
	if got := strategyOf(companion); len(got) != 2 || got["allow-auto-update"] != "N" || got["update-channel"] != "beta" {
		t.Errorf("Companion strategy %v, want %v", got, want)
	}
	if got := strategyOf(desktopIdentity(deviceID, deviceUUID, "normal")); got["allow-auto-update"] != "N" || got["update-channel"] != "beta" {
		t.Errorf("Desktop strategy %v, want it to carry %v", got, want)
	}
	if err := srv.db.SetOrgSetting("org-up", "policy_update", `{"auto_update":true,"channel":"dev"}`); err != nil {
		t.Fatal(err)
	}
	if got := strategyOf(companion); len(got) != 1 || got["allow-auto-update"] != "Y" {
		t.Errorf("with Development builds: %v", got)
	}
	// The apps hand a setting back to the device when a sealed answer no
	// longer carries it (the client's apply_strategy_options), so a
	// cleared policy must leave both options out of every sealed answer
	if err := srv.db.SetOrgSetting("org-up", "policy_update", `{}`); err != nil {
		t.Fatal(err)
	}
	for _, identity := range []map[string]any{companion, desktopIdentity(deviceID, deviceUUID, "normal")} {
		got := strategyOf(identity)
		if _, ok := got["allow-auto-update"]; ok {
			t.Errorf("cleared policy still sends allow-auto-update: %v", got)
		}
		if _, ok := got["update-channel"]; ok {
			t.Errorf("cleared policy still sends update-channel: %v", got)
		}
	}
}

// Share idle time with the server reaches the apps that know it, Companion
// included; one that doesn't would keep it as the person's own choice.
func TestTheIdleTimePolicyReachesTheAppsThatKnowIt(t *testing.T) {
	srv, deviceID, deviceUUID, priv, responsePub, responsePriv := newConnectionModeFixture(t)
	if err := srv.db.CreateOrganization(&db.Organization{ID: "org-idle", Name: "Org", Slug: "org-idle"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-idle", DeviceID: deviceID}); err != nil {
		t.Fatal(err)
	}
	seq := uint64(0)
	optionOf := func(sku string, capabilities ...string) any {
		seq++
		identity := desktopIdentity(deviceID, deviceUUID, "normal")
		identity["product_sku"], identity["capabilities"] = sku, capabilities
		sealed := openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID,
			sealClientHeartbeat(t, srv, deviceID, priv, seq, identity, responsePub)), responsePriv)
		if taken := sealed["idle_time_taken"] == true; taken != slices.Contains(capabilities, CapIdleTime) {
			t.Errorf("%s with %v hears that the server takes the idle time: %v", sku, capabilities, taken)
		}
		strategy, _ := sealed["strategy"].(map[string]any)
		options, _ := strategy["config_options"].(map[string]any)
		return options["telemetry-idle-enabled"]
	}
	for _, step := range []struct {
		policy string
		want   any
	}{{`{"share_idle_time":true}`, "Y"}, {`{"share_idle_time":false}`, "N"}, {`{}`, nil}} {
		if err := srv.db.SetOrgSetting("org-idle", "policy_security", step.policy); err != nil {
			t.Fatal(err)
		}
		for _, sku := range []string{"neodesk-desktop", "neodesk-companion"} {
			if got := optionOf(sku, "telemetry.metrics", CapIdleTime); got != step.want {
				t.Errorf("%s with %s gets %v, want %v", sku, step.policy, got, step.want)
			}
			if got := optionOf(sku, "telemetry.metrics"); got != nil {
				t.Errorf("an older %s with %s gets %v", sku, step.policy, got)
			}
		}
	}
}

// Update NeoDesk Headless automatically (#1340) reaches NeoDesk Headless
// only, and nothing but this setting starts it: neither Install updates
// automatically nor one of several organizations.
func TestHeadlessUpdatePolicyReachesHeadlessOnly(t *testing.T) {
	srv, deviceID, deviceUUID, priv, responsePub, responsePriv := newConnectionModeFixture(t)
	join := func(org string) {
		t.Helper()
		if err := srv.db.CreateOrganization(&db.Organization{ID: org, Name: org, Slug: org}); err != nil {
			t.Fatal(err)
		}
		if err := srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: org, DeviceID: deviceID}); err != nil {
			t.Fatal(err)
		}
	}
	set := func(org, group, policy string) {
		t.Helper()
		if err := srv.db.SetOrgSetting(org, "policy_"+group, policy); err != nil {
			t.Fatal(err)
		}
	}
	seq := uint64(0)
	told := func(identity map[string]any) any {
		t.Helper()
		seq++
		sealed := openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID,
			sealClientHeartbeat(t, srv, deviceID, priv, seq, identity, responsePub)), responsePriv)
		strategy, _ := sealed["strategy"].(map[string]any)
		options, _ := strategy["config_options"].(map[string]any)
		return options["allow-headless-auto-update"]
	}
	headless := headlessIdentity(deviceID, deviceUUID, "ops", false)

	join("one")
	set("one", "update", `{"auto_update":true,"channel":"stable"}`)
	if got := told(headless); got != nil {
		t.Fatalf("Install updates automatically reached Headless: %v", got)
	}
	set("one", "security", `{"auto_update_headless":true}`)
	if got := told(headless); got != "Y" {
		t.Fatalf("switched on: %v", got)
	}
	for _, sku := range []string{"neodesk-desktop", companionSKU} {
		other := headlessIdentity(deviceID, deviceUUID, "", false)
		other["product_sku"] = sku
		if got := told(other); got != nil {
			t.Errorf("%s got the switch of Headless: %v", sku, got)
		}
	}
	join("two")
	if got := told(headless); got != "N" {
		t.Errorf("one of two organizations switched it on for both: %v", got)
	}
	set("two", "security", `{"auto_update_headless":true}`)
	if got := told(headless); got != "Y" {
		t.Errorf("both switched it on: %v", got)
	}
	set("one", "security", `{}`)
	set("two", "security", `{}`)
	if got := told(headless); got != nil {
		t.Errorf("a cleared setting is still sent: %v", got)
	}
}
