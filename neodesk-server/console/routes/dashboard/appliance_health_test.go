package dashboard

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/updater"
)

func writeSelfSignedCert(t *testing.T, path string, notAfter time.Time) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "neodesk.local"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestServerStatusApplianceHealthOmittedOffAppliance(t *testing.T) {
	w := newWorld(t, nil, map[string]string{"id_ed25519.pub": validKey})
	w.api.set("/api/health/detail", health)
	rec := w.get("admin", "/api/server/status")
	if rec.Code != 200 {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "appliance_health") {
		t.Fatalf("non-appliance response must omit appliance_health: %s", rec.Body.String())
	}
}

func TestServerStatusApplianceHealthPopulatedForAdmin(t *testing.T) {
	w := newWorld(t, nil, map[string]string{"id_ed25519.pub": validKey})
	w.api.set("/api/health/detail", health)

	dataDir := t.TempDir()
	certPath := filepath.Join(dataDir, "neodesk.crt")
	writeSelfSignedCert(t, certPath, time.Now().Add(120*24*time.Hour))

	w.cfg.Appliance = true
	w.cfg.DataDir = dataDir
	w.cfg.HTTPS = true
	w.cfg.CertFile = certPath

	appDir := updater.ApplianceDir(dataDir)
	_ = os.MkdirAll(appDir, 0o755)
	_ = updater.WriteApplianceResult(dataDir, updater.ApplianceResult{
		From: "4.1.0", To: "4.2.0", Outcome: updater.OutcomeRolledBack, At: time.Now().UTC(),
	})
	_ = updater.WriteSSHStatus(dataDir, updater.SSHStatus{
		Enabled: true, User: updater.SSHUser, Keys: []updater.SSHKey{{Fingerprint: "SHA256:abc"}},
	})
	_ = updater.WriteOSStatus(dataDir, updater.OSStatus{
		At: time.Now().UTC(), Updates: 5, SecurityUpdates: 2, RestartNeeded: true, ClockSynced: true,
	})

	// Viewer without server.config does not get appliance_health.
	vRec := w.get("viewer", "/api/server/status")
	if strings.Contains(vRec.Body.String(), "appliance_health") {
		t.Fatalf("viewer should not see appliance_health: %s", vRec.Body.String())
	}

	// Admin gets full appliance_health.
	aRec := w.get("admin", "/api/server/status")
	if aRec.Code != 200 {
		t.Fatalf("admin status: %d %s", aRec.Code, aRec.Body.String())
	}
	var resp struct {
		Data struct {
			ApplianceHealth *ApplianceHealth `json:"appliance_health"`
		} `json:"data"`
	}
	if err := json.Unmarshal(aRec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	ah := resp.Data.ApplianceHealth
	if ah == nil {
		t.Fatalf("expected appliance_health in response: %s", aRec.Body.String())
	}
	if ah.Disk == nil || ah.Disk.TotalBytes <= 0 {
		t.Errorf("expected disk health, got %+v", ah.Disk)
	}
	if ah.Update == nil || ah.Update.Status != "rolled_back" {
		t.Errorf("expected rolled_back update health, got %+v", ah.Update)
	}
	if ah.OSUpdates == nil || ah.OSUpdates.Status != "reboot_required" || ah.OSUpdates.SecurityUpdates != 2 {
		t.Errorf("expected reboot_required OS health, got %+v", ah.OSUpdates)
	}
	if ah.SSH == nil || !ah.SSH.Enabled || ah.SSH.KeyCount != 1 {
		t.Errorf("expected enabled SSH with 1 key, got %+v", ah.SSH)
	}
	if ah.TLS == nil || !ah.TLS.SelfSigned || ah.TLS.Status != "self_signed" {
		t.Errorf("expected self_signed TLS health, got %+v", ah.TLS)
	}
}
