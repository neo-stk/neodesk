package meshcentral

import (
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

func TestNewMeshIDHexLength(t *testing.T) {
	id, err := NewMeshIDHex()
	if err != nil {
		t.Fatal(err)
	}
	if len(id) != 96 {
		t.Fatalf("mesh id len %d, want 96", len(id))
	}
	if !IsValidMeshIDHex(id) {
		t.Fatalf("generated id not valid: %s", id)
	}
	if IsValidMeshIDHex("EDBE1BE377EFC5B6D11DE0D50FED96017ADFAD0") {
		t.Fatal("legacy 40-char placeholder must not be valid")
	}
}

func TestEnsureGroupMeshIDsStable(t *testing.T) {
	gw, _ := newTestGateway(t)
	g1, err := gw.ListGroups()
	if err != nil {
		t.Fatal(err)
	}
	if len(g1) != 1 || g1[0].ID != "default" {
		t.Fatalf("expected default group, got %+v", g1)
	}
	if !IsValidMeshIDHex(g1[0].MeshID) || len(NormalizeMeshIDHex(g1[0].MeshID)) != 96 {
		t.Fatalf("default mesh_id invalid: %q", g1[0].MeshID)
	}
	first := g1[0].MeshID
	g2, err := gw.ListGroups()
	if err != nil {
		t.Fatal(err)
	}
	if g2[0].MeshID != first {
		t.Fatalf("mesh_id rotated on second list: %q vs %q", first, g2[0].MeshID)
	}
}

func TestEnsureGroupMeshIDsMigratesLegacy(t *testing.T) {
	gw, _ := newTestGateway(t)
	if err := gw.persistGroups([]MeshGroup{{ID: "lab", Name: "Lab"}}); err != nil {
		t.Fatal(err)
	}
	groups, err := gw.ListGroups()
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].ID != "lab" {
		t.Fatalf("unexpected groups: %+v", groups)
	}
	if !IsValidMeshIDHex(groups[0].MeshID) {
		t.Fatalf("migrated mesh_id invalid: %q", groups[0].MeshID)
	}
	again, err := gw.ListGroups()
	if err != nil {
		t.Fatal(err)
	}
	if again[0].MeshID != groups[0].MeshID {
		t.Fatalf("migrated mesh_id not stable: %q vs %q", groups[0].MeshID, again[0].MeshID)
	}
}

func TestResolveMeshIDHexRejectsLegacyPlaceholder(t *testing.T) {
	gw, _ := newTestGateway(t)
	got, err := gw.ResolveMeshIDHex("EDBE1BE377EFC5B6D11DE0D50FED96017ADFAD0")
	if err != nil {
		t.Fatal(err)
	}
	if !IsValidMeshIDHex(got) || len(got) != 96 {
		t.Fatalf("ResolveMeshIDHex fallback invalid: %q", got)
	}
	if strings.EqualFold(got, "EDBE1BE377EFC5B6D11DE0D50FED96017ADFAD0") {
		t.Fatal("legacy placeholder accepted as MeshID")
	}
}

func TestBuildMSHMeshIDLength(t *testing.T) {
	gw, _ := newTestGateway(t)
	msh, err := gw.BuildMSH("NeoDesk Mesh", "", "wss://example.com/agent.ashx")
	if err != nil {
		t.Fatal(err)
	}
	assertMSHMeshID96(t, msh)
	if strings.Contains(strings.ToUpper(msh), "EDBE1BE377EFC5B6D11DE0D50FED96017ADFAD0") {
		t.Fatal("legacy placeholder still present in .msh")
	}
	if !strings.Contains(msh, "ServerID="+gw.ServerID()) {
		t.Fatal("ServerID missing from .msh")
	}
}

func TestBuildMSHAcceptsExplicit64Hex(t *testing.T) {
	gw, _ := newTestGateway(t)
	explicit := strings.Repeat("ab", 32) // 64 hex
	msh, err := gw.BuildMSH("Lab", explicit, "wss://example.com/agent.ashx")
	if err != nil {
		t.Fatal(err)
	}
	line := meshIDLine(msh)
	if !strings.EqualFold(line, "0x"+explicit) {
		t.Fatalf("MeshID=%s want 0x%s", line, explicit)
	}
}

func meshIDLine(msh string) string {
	for _, line := range strings.Split(msh, "\n") {
		if strings.HasPrefix(line, "MeshID=") {
			return strings.TrimPrefix(line, "MeshID=")
		}
	}
	return ""
}

func assertMSHMeshID96(t *testing.T, msh string) {
	t.Helper()
	line := meshIDLine(msh)
	hexPart := strings.TrimPrefix(line, "0x")
	if len(hexPart) != 96 {
		t.Fatalf("MeshID hex len %d, want 96; got %s", len(hexPart), line)
	}
	if !IsValidMeshIDHex(hexPart) {
		t.Fatalf("invalid MeshID: %s", line)
	}
}

// TestBuildMSHWritesOneLineEach: a name or server address with a line
// break or another control character adds no line to the file, so a link
// cannot slip a second MeshServer= into it (L383).
func TestBuildMSHWritesOneLineEach(t *testing.T) {
	gw, _ := newTestGateway(t)
	msh, err := gw.BuildMSH("Lab\nMeshServer=wss://evil.example/agent.ashx\r\nX=1", "", "wss://good.example/agent.ashx\nMeshServer=wss://evil.example/agent.ashx")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(msh, "\n"), "\n")
	if len(lines) != 5 {
		t.Fatalf("the file has %d lines, want 5:\n%s", len(lines), msh)
	}
	servers := 0
	for _, line := range lines {
		if strings.HasPrefix(line, "MeshServer=") {
			servers++
		}
		if strings.ContainsAny(line, "\r\x00") {
			t.Errorf("a control character in %q", line)
		}
	}
	if servers != 1 || strings.Contains(msh, "MeshServer=wss://evil.example") {
		t.Errorf("the file names another server:\n%s", msh)
	}
}

// groupsDB fails to read the groups while failing is set.
type groupsDB struct {
	db.Database
	failing bool
}

func (d *groupsDB) GetConfig(key string) (string, error) {
	if d.failing && key == "mesh_groups" {
		return "", errors.New("connection reset")
	}
	return d.Database.GetConfig(key)
}

// Groups that can't be read, for a moment or because their text is damaged,
// are an error everywhere and stay as they are stored.
func TestGroupsThatCannotBeReadStay(t *testing.T) {
	gw, _ := newTestGateway(t)
	id := strings.Repeat("ab", 48)
	if err := gw.SaveGroups([]MeshGroup{{ID: "default", Name: "Default", MeshID: id}, {ID: "lab", Name: "Lab", MeshID: strings.Repeat("cd", 48)}}); err != nil {
		t.Fatal(err)
	}
	database := &groupsDB{Database: gw.db}
	gw.db = database
	raw, err := hex.DecodeString(id)
	if err != nil {
		t.Fatal(err)
	}
	stays := func(when string) {
		t.Helper()
		before, err := database.Database.GetConfig("mesh_groups")
		if err != nil {
			t.Fatal(err)
		}
		_, listErr := gw.ListGroups()
		_, knownErr := gw.knownMesh(raw)
		_, mshErr := gw.BuildMSH("Lab", "", "wss://example.com/agent.ashx")
		saveErr := gw.SaveGroups([]MeshGroup{{ID: "default", Name: "Default"}})
		if listErr == nil || knownErr == nil || mshErr == nil || saveErr == nil {
			t.Errorf("%s: list %v, agent %v, .msh %v, save %v, want an error each", when, listErr, knownErr, mshErr, saveErr)
		}
		if after, err := database.Database.GetConfig("mesh_groups"); err != nil || after != before {
			t.Errorf("%s: the stored groups changed from %s to %s (%v)", when, before, after, err)
		}
	}

	database.failing = true
	stays("while the read fails")
	database.failing = false
	if groups, err := gw.ListGroups(); err != nil || len(groups) != 2 {
		t.Errorf("afterwards: %+v, %v", groups, err)
	}
	if known, err := gw.knownMesh(raw); err != nil || !known {
		t.Errorf("the agent of the group afterwards: %v, %v", known, err)
	}

	if err := gw.db.SetConfig("mesh_groups", `[{"id":"default","name":"Def`); err != nil {
		t.Fatal(err)
	}
	stays("with a damaged text")
}
