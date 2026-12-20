package dashboard

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"os"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/updater"
)

// ApplianceHealth summarizes VM appliance self-health for Admin Home.
// Only populated on appliance installs so non-appliance responses are unchanged.
type ApplianceHealth struct {
	Disk      *ApplianceDiskHealth   `json:"disk,omitempty"`
	Update    *ApplianceUpdateHealth `json:"update,omitempty"`
	OSUpdates *ApplianceOSHealth     `json:"os_updates,omitempty"`
	SSH       *ApplianceSSHHealth    `json:"ssh,omitempty"`
	TLS       *ApplianceTLSHealth    `json:"tls,omitempty"`
}

type ApplianceDiskHealth struct {
	Status     string `json:"status"`
	FreeBytes  int64  `json:"free_bytes"`
	TotalBytes int64  `json:"total_bytes"`
}

type ApplianceUpdateHealth struct {
	Status           string `json:"status"`
	AvailableVersion string `json:"available_version,omitempty"`
	LastOutcome      string `json:"last_outcome,omitempty"`
	Step             string `json:"step,omitempty"`
}

type ApplianceOSHealth struct {
	Status          string `json:"status"`
	SecurityUpdates int    `json:"security_updates"`
	Updates         int    `json:"updates"`
	RestartNeeded   bool   `json:"restart_needed"`
	ClockSynced     bool   `json:"clock_synced"`
}

type ApplianceSSHHealth struct {
	Enabled  bool `json:"enabled"`
	KeyCount int  `json:"key_count"`
}

type ApplianceTLSHealth struct {
	Status        string     `json:"status"`
	SelfSigned    bool       `json:"self_signed"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	DaysRemaining *int       `json:"days_remaining,omitempty"`
}

func (h *handlers) applianceHealth(cfg *config.Config) *ApplianceHealth {
	if cfg == nil || !cfg.Appliance {
		return nil
	}
	now := h.now().UTC()
	dir := cfg.DataDir
	if h.d.Updater != nil && h.d.Updater.DataDir() != "" {
		dir = h.d.Updater.DataDir()
	}
	ah := &ApplianceHealth{}

	if dir != "" {
		if free, total, _, err := updater.StatFree(dir); err == nil {
			ah.Disk = &ApplianceDiskHealth{
				Status:     classifyDisk(free, total),
				FreeBytes:  free,
				TotalBytes: total,
			}
		}

		upd := &ApplianceUpdateHealth{Status: "ok"}
		if prog := updater.ReadApplianceProgress(dir); prog != nil {
			upd.Status = "installing"
			upd.Step = prog.Step
		} else if updater.ApplianceRequestWaits(dir) {
			upd.Status = "installing"
			upd.Step = "requested"
		} else if res := updater.ReadApplianceResult(dir); res != nil {
			upd.LastOutcome = res.Outcome
			switch res.Outcome {
			case updater.OutcomeRolledBack:
				upd.Status = "rolled_back"
			case updater.OutcomeFailed:
				upd.Status = "failed"
			}
		}
		ah.Update = upd

		if st := updater.ReadOSStatus(dir); st != nil {
			osH := &ApplianceOSHealth{
				Status:          "ok",
				SecurityUpdates: st.SecurityUpdates,
				Updates:         st.Updates,
				RestartNeeded:   st.RestartNeeded,
				ClockSynced:     st.ClockSynced,
			}
			switch {
			case st.RestartNeeded:
				osH.Status = "reboot_required"
			case st.SecurityUpdates > 0 && st.SecuritySince != nil && now.Sub(*st.SecuritySince) > 48*time.Hour:
				osH.Status = "overdue"
			case st.SecurityUpdates > 0:
				osH.Status = "waiting"
			}
			ah.OSUpdates = osH
		}

		sshSt := updater.ReadSSHStatus(dir)
		ah.SSH = &ApplianceSSHHealth{
			Enabled:  sshSt.Enabled,
			KeyCount: len(sshSt.Keys),
		}
	}

	if cfg.CertFile != "" {
		if tlsH := inspectTLSCert(cfg.CertFile, now); tlsH != nil {
			ah.TLS = tlsH
		}
	}

	return ah
}

func classifyDisk(free, total int64) string {
	const (
		criticalBytes int64 = 512 << 20
		lowBytes      int64 = 2 << 30
	)
	if free < criticalBytes || (total > 0 && free*100/total < 5) {
		return "critical"
	}
	if free < lowBytes || (total > 0 && free*100/total < 15) {
		return "low"
	}
	return "ok"
}

func inspectTLSCert(certPath string, now time.Time) *ApplianceTLSHealth {
	raw, err := os.ReadFile(certPath)
	if err != nil {
		return nil
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil
	}
	selfSigned := bytes.Equal(cert.RawSubject, cert.RawIssuer) &&
		cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) == nil
	exp := cert.NotAfter.UTC()
	days := int(exp.Sub(now) / (24 * time.Hour))
	status := "ok"
	switch {
	case now.After(exp):
		status = "expired"
	case exp.Sub(now) < 30*24*time.Hour:
		status = "expiring"
	case selfSigned:
		status = "self_signed"
	}
	return &ApplianceTLSHealth{
		Status:        status,
		SelfSigned:    selfSigned,
		ExpiresAt:     &exp,
		DaysRemaining: &days,
	}
}
