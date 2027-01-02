package api

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/brandmode"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/textlist"
)

// ---------------------------------------------------------------------------
//  Branding configuration — served to the NeoDesk apps (public, no auth)
// ---------------------------------------------------------------------------

const (
	brandingSchemaVersion = 1
	brandingMaxFieldLen   = 256
	brandingMaxWebsiteLen = 512
	brandingMaxLogoBytes  = 512_000
	// brandingMaxIconBytes is the largest icon, decoded. It is the logo's.
	brandingMaxIconBytes = brandingMaxLogoBytes
	// brandingMaxSaveBytes is the largest body of POST /api/branding: a
	// logo and an icon at their limits as base64 (4/3 of each, 1.33 MiB
	// together) with the text fields beside them.
	brandingMaxSaveBytes = 4 * brandingMaxLogoBytes
)

// BrandingLogo is an optional image payload for the NeoDesk apps.
type BrandingLogo struct {
	Mime       string `json:"mime,omitempty"`
	DataBase64 string `json:"data_base64,omitempty"`
	URL        string `json:"url,omitempty"`
}

// BrandingIcon is the square app icon for NeoDesk desktop clients: a PNG,
// embedded. There is no URL form.
type BrandingIcon struct {
	Mime       string `json:"mime"`
	DataBase64 string `json:"data_base64"`
}

// BrandingNeoDeskProfile lists fields NeoDesk clients should apply.
type BrandingNeoDeskProfile struct {
	Apply []string `json:"apply"`
}

// BrandingRustDeskProfile is the heartbeat-safe subset for stock RustDesk.
type BrandingRustDeskProfile struct {
	ConfigOptions map[string]string `json:"config_options,omitempty"`
}

// BrandingProfiles separates NeoDesk-rich and RustDesk-compatible projections.
type BrandingProfiles struct {
	NeoDesk  BrandingNeoDeskProfile  `json:"neodesk"`
	RustDesk BrandingRustDeskProfile `json:"rustdesk"`
}

// BrandingConfig is the payload returned by GET /api/branding.
// NeoDesk Desktop and the Companion fetch this to apply company theming.
// Legacy fields are preserved for older clients / enrollment payloads.
type BrandingConfig struct {
	SchemaVersion int    `json:"schema_version"`
	Revision      string `json:"revision"`
	// Mode is the server's branding mode, "neodesk" or "custom" (package
	// brandmode). In NeoDesk mode every other field holds NeoDesk's
	// defaults and the client shows its own branding.
	Mode string `json:"mode"`
	// PoweredBy says that the client must show the "Powered by NeoDesk"
	// badge next to the hoster's branding. It is the server's decision
	// (the gate's answer, see poweredBy): true in custom mode unless this
	// server may hide the badge and does, false in NeoDesk mode. A client
	// that gets custom branding without this field (an older server)
	// shows the badge.
	PoweredBy      bool              `json:"powered_by"`
	CompanyName    string            `json:"company_name"`
	Phone          string            `json:"phone,omitempty"`
	Email          string            `json:"email,omitempty"`
	Website        string            `json:"website,omitempty"`
	AccentColor    string            `json:"accent_color"`
	SupportContact string            `json:"support_contact"`
	Logo           *BrandingLogo     `json:"logo,omitempty"`
	Icon           *BrandingIcon     `json:"icon,omitempty"`
	Colors         map[string]string `json:"colors,omitempty"`
	Profiles       BrandingProfiles  `json:"profiles"`
	SyncModes      []SyncModeOption  `json:"sync_modes"`
}

// SyncModeOption describes a sync speed tier for enrollment approval UI.
type SyncModeOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

var defaultSyncModes = []SyncModeOption{
	{ID: "silent", Label: "Silent", Description: "Minimal telemetry — CPU/RAM every 60s, no software scan"},
	{ID: "standard", Label: "Standard", Description: "Balanced — 30s telemetry, 5min disk, 6h software"},
	{ID: "turbo", Label: "Turbo", Description: "Aggressive — 10s telemetry, 1min disk, 30min software"},
}

var (
	accentColorRegexp = regexp.MustCompile(`(?i)^#([0-9a-f]{6}|[0-9a-f]{3})$`)
	allowedLogoMimes  = map[string]bool{
		"image/png":  true,
		"image/jpeg": true,
		"image/jpg":  true,
		"image/webp": true,
	}
)

func defaultNeoDeskApply() []string {
	return []string{"company_name", "phone", "email", "website", "logo", "icon", "accent_color", "powered_by"}
}

// defaultBrandingConfig is the client branding of NeoDesk itself: what a
// server in NeoDesk mode sends, and what the stored values are laid over.
// Its revision "0" tells a NeoDesk app that there is no branding of the
// server's own to apply.
func defaultBrandingConfig() BrandingConfig {
	return BrandingConfig{
		SchemaVersion:  brandingSchemaVersion,
		Revision:       "0",
		Mode:           brandmode.NeoDesk,
		CompanyName:    brandmode.DefaultCompanyName,
		AccentColor:    brandmode.DefaultAccentColor,
		SupportContact: "",
		SyncModes:      defaultSyncModes,
		Profiles: BrandingProfiles{
			NeoDesk:  BrandingNeoDeskProfile{Apply: defaultNeoDeskApply()},
			RustDesk: BrandingRustDeskProfile{ConfigOptions: map[string]string{}},
		},
	}
}

// brandingMode is the server's branding mode (package brandmode), the row
// "branding_mode" of server_config. The console stores it. A server that
// has none stored, because its console never ran, is in custom mode when
// its client branding differs from the defaults.
func (s *Server) brandingMode() string {
	if s == nil || s.db == nil {
		return brandmode.NeoDesk
	}
	if mode, err := s.db.GetConfig(brandmode.Key); err == nil && brandmode.Valid(mode) {
		return mode
	}
	customised := brandmode.ClientCustomised(func(key string) string {
		value, _ := s.db.GetConfig(key)
		return value
	})
	if customised {
		return brandmode.Custom
	}
	return brandmode.NeoDesk
}

// loadBrandingConfig is the client branding in effect, which desktop
// clients are sent: the NeoDesk defaults in NeoDesk mode whatever is
// stored, and in custom mode the stored values, each empty one as its
// default.
func (s *Server) loadBrandingConfig() BrandingConfig {
	if s.brandingMode() != brandmode.Custom {
		return defaultBrandingConfig()
	}
	cfg := s.storedBrandingConfig()
	// Revision "0" tells a client there is no branding of the server's
	// own. A custom server whose client branding was never saved has no
	// revision yet, and still has one to show: the mode and the badge.
	if cfg.Revision == "" || cfg.Revision == "0" {
		cfg.Revision = "1"
	}
	return cfg
}

// brandingETag is the validator of GET /api/branding. The revision alone
// does not name the answer: the mode and the badge can change without a
// save of the client branding (a server gets its mode at the upgrade), and
// a client that sent the old validator must then get the new answer.
func brandingETag(cfg BrandingConfig) string {
	badge := "0"
	if cfg.PoweredBy {
		badge = "1"
	}
	return fmt.Sprintf(`"%s-%s-%s"`, cfg.Revision, cfg.Mode, badge)
}

// storedBrandingConfig reads the client branding from server_config over
// the defaults, whatever the mode: what the settings page edits, and what
// custom mode sends. Mode is the server's mode, and PoweredBy the badge's
// answer for it.
func (s *Server) storedBrandingConfig() BrandingConfig {
	cfg := defaultBrandingConfig()

	if s == nil || s.db == nil {
		return cfg
	}
	cfg.Mode = s.brandingMode()
	cfg.PoweredBy = cfg.Mode == brandmode.Custom && s.poweredBy()

	if v, err := s.db.GetConfig("branding_company_name"); err == nil && v != "" {
		cfg.CompanyName = v
		cfg.Profiles.RustDesk.ConfigOptions = rustDeskConfigOptions(v)
	}
	if v, err := s.db.GetConfig("branding_phone"); err == nil && v != "" {
		cfg.Phone = v
	}
	if v, err := s.db.GetConfig("branding_email"); err == nil && v != "" {
		cfg.Email = v
	}
	if v, err := s.db.GetConfig("branding_website"); err == nil && v != "" {
		cfg.Website = v
	}
	if v, err := s.db.GetConfig("branding_accent_color"); err == nil && v != "" {
		cfg.AccentColor = v
	}
	if v, err := s.db.GetConfig("branding_support_contact"); err == nil && v != "" {
		cfg.SupportContact = v
	}
	if v, err := s.db.GetConfig("branding_colors"); err == nil && v != "" {
		var colors map[string]string
		if json.Unmarshal([]byte(v), &colors) == nil {
			cfg.Colors = colors
		}
	}
	if v, err := s.db.GetConfig("branding_logo"); err == nil && v != "" {
		var logo BrandingLogo
		if json.Unmarshal([]byte(v), &logo) == nil && (logo.DataBase64 != "" || logo.URL != "") {
			cfg.Logo = &logo
		}
	}
	if v, err := s.db.GetConfig("branding_icon"); err == nil && v != "" {
		var icon BrandingIcon
		if json.Unmarshal([]byte(v), &icon) == nil && icon.DataBase64 != "" {
			cfg.Icon = &icon
		}
	}
	if v, err := s.db.GetConfig("branding_revision"); err == nil && v != "" {
		cfg.Revision = v
	}

	return cfg
}

// rustDeskConfigOptions is what a stock RustDesk client gets of a custom
// branding through its heartbeat: the hoster's product name as
// display-name, when one is stored.
func rustDeskConfigOptions(storedName string) map[string]string {
	out := map[string]string{}
	if name := strings.TrimSpace(storedName); name != "" {
		out["display-name"] = name
	}
	return out
}

func brandingRevisionMillis(cfg BrandingConfig) int64 {
	if ms, err := strconv.ParseInt(cfg.Revision, 10, 64); err == nil {
		return ms
	}
	return 0
}

func stripHTMLLike(s string) string {
	s = strings.ReplaceAll(s, "<", "")
	s = strings.ReplaceAll(s, ">", "")
	return strings.TrimSpace(s)
}

func validateAccentColor(color string) error {
	color = strings.TrimSpace(color)
	if color == "" {
		return nil
	}
	if !accentColorRegexp.MatchString(color) {
		return fmt.Errorf("accent_color must be #RGB or #RRGGBB")
	}
	return nil
}

func validateBrandingLogo(logo *BrandingLogo) error {
	logo.Mime = strings.ToLower(strings.TrimSpace(logo.Mime))
	logo.DataBase64 = strings.TrimSpace(logo.DataBase64)
	logo.URL = strings.TrimSpace(logo.URL)

	if logo.DataBase64 == "" && logo.URL == "" {
		return nil
	}
	if logo.DataBase64 != "" {
		if logo.Mime == "" {
			return fmt.Errorf("logo.mime is required with data_base64")
		}
		if !allowedLogoMimes[logo.Mime] {
			return fmt.Errorf("logo.mime must be image/png, image/jpeg, or image/webp")
		}
		raw, err := base64.StdEncoding.DecodeString(logo.DataBase64)
		if err != nil {
			// Accept URL-safe / raw without padding variants used by browsers.
			raw, err = base64.RawStdEncoding.DecodeString(logo.DataBase64)
			if err != nil {
				return fmt.Errorf("logo.data_base64 is invalid")
			}
		}
		if len(raw) == 0 || len(raw) > brandingMaxLogoBytes {
			return fmt.Errorf("logo must be between 1 byte and %s", humanize.System(time.UTC).Bytes(brandingMaxLogoBytes))
		}
		logo.URL = "" // prefer embedded payload when both present
	}
	if logo.URL != "" {
		lower := strings.ToLower(logo.URL)
		if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") {
			return fmt.Errorf("logo.url must be http(s)")
		}
		if strings.ContainsAny(logo.URL, "<>\"'") {
			return fmt.Errorf("logo.url contains invalid characters")
		}
		if utf8.RuneCountInString(logo.URL) > brandingMaxWebsiteLen {
			return fmt.Errorf("logo.url is too long")
		}
	}
	return nil
}

// pngSignature is how every PNG file starts.
var pngSignature = []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}

// validateBrandingIcon checks an icon a save names: a PNG, by its mime
// and by its bytes, of at most brandingMaxIconBytes decoded. An icon
// without mime and data removes the stored one, as clear_icon does.
func validateBrandingIcon(icon *BrandingIcon) error {
	icon.Mime = strings.ToLower(strings.TrimSpace(icon.Mime))
	icon.DataBase64 = strings.TrimSpace(icon.DataBase64)
	if icon.Mime == "" && icon.DataBase64 == "" {
		return nil
	}
	if icon.DataBase64 == "" {
		return fmt.Errorf("icon.data_base64 is required")
	}
	if icon.Mime != "image/png" {
		return fmt.Errorf("icon.mime must be image/png")
	}
	raw, err := base64.StdEncoding.DecodeString(icon.DataBase64)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(icon.DataBase64)
		if err != nil {
			return fmt.Errorf("icon.data_base64 is invalid")
		}
	}
	if len(raw) > brandingMaxIconBytes {
		return fmt.Errorf("icon must be at most %s", humanize.System(time.UTC).Bytes(brandingMaxIconBytes))
	}
	if !bytes.HasPrefix(raw, pngSignature) {
		return fmt.Errorf("icon must be a PNG file")
	}
	icon.DataBase64 = base64.StdEncoding.EncodeToString(raw)
	return nil
}

func sameDeviceUUID(stored, incoming string) bool {
	stored = strings.TrimSpace(stored)
	incoming = strings.TrimSpace(incoming)
	if stored == "" || incoming == "" {
		return stored == incoming
	}
	if stored == incoming {
		return true
	}

	for _, value := range []string{stored, incoming} {
		decoded, err := hex.DecodeString(value)
		if err == nil {
			if value == stored && string(decoded) == incoming {
				return true
			}
			if value == incoming && string(decoded) == stored {
				return true
			}
		}
	}
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		decoded, err := encoding.DecodeString(incoming)
		if err == nil && string(decoded) == stored {
			return true
		}
		decoded, err = encoding.DecodeString(stored)
		if err == nil && string(decoded) == incoming {
			return true
		}
	}
	return false
}

// brandingEmail is the Email of the client branding as it is stored:
// trimmed, empty or one address without a display name.
func brandingEmail(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	if !validEmail(v) || utf8.RuneCountInString(v) > brandingMaxFieldLen {
		return "", errors.New("Email must be one address, such as support@example.com")
	}
	return v, nil
}

// brandingWebsite is the Website of the client branding as it is stored:
// trimmed, empty or an absolute http or https address with a host.
func brandingWebsite(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		strings.ContainsAny(v, " <>\"\x00") || utf8.RuneCountInString(v) > brandingMaxWebsiteLen {
		return "", errors.New("Website must be an http or https address, such as https://example.com")
	}
	return v, nil
}

func clipBrandingField(s string, max int) string {
	s = stripHTMLLike(s)
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max])
}

// handleGetBranding returns the branding configuration.
// Public endpoint — no authentication required.
// GET /api/branding
func (s *Server) handleGetBranding(w http.ResponseWriter, r *http.Request) {
	cfg := s.loadBrandingConfig()
	etag := brandingETag(cfg)
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, max-age=60")
	if strings.TrimSpace(r.Header.Get("If-None-Match")) == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(cfg)
}

// handleSaveBranding saves branding configuration. Admin only.
// POST /api/branding
func (s *Server) handleSaveBranding(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, brandingMaxSaveBytes)
	var req struct {
		CompanyName    *string           `json:"company_name"`
		Phone          *string           `json:"phone"`
		Email          *string           `json:"email"`
		Website        *string           `json:"website"`
		AccentColor    *string           `json:"accent_color"`
		SupportContact *string           `json:"support_contact"`
		Colors         map[string]string `json:"colors"`
		Logo           *BrandingLogo     `json:"logo"`
		ClearLogo      *bool             `json:"clear_logo"`
		Icon           *BrandingIcon     `json:"icon"`
		ClearIcon      *bool             `json:"clear_icon"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	if req.AccentColor != nil {
		if err := validateAccentColor(*req.AccentColor); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if req.Logo != nil {
		if err := validateBrandingLogo(req.Logo); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	clearIcon := req.ClearIcon != nil && *req.ClearIcon
	if req.Icon != nil && !clearIcon {
		if err := validateBrandingIcon(req.Icon); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	// Every client reads these on the public GET /api/branding: an email
	// that is an address, a website that is an http or https address, or
	// nothing (L385)
	if req.Email != nil {
		email, err := brandingEmail(*req.Email)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		req.Email = &email
	}
	if req.Website != nil {
		website, err := brandingWebsite(*req.Website)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		req.Website = &website
	}

	if req.CompanyName != nil {
		s.db.SetConfig("branding_company_name", clipBrandingField(*req.CompanyName, brandingMaxFieldLen))
	}
	if req.Phone != nil {
		s.db.SetConfig("branding_phone", clipBrandingField(*req.Phone, brandingMaxFieldLen))
	}
	if req.Email != nil {
		s.db.SetConfig("branding_email", clipBrandingField(*req.Email, brandingMaxFieldLen))
	}
	if req.Website != nil {
		s.db.SetConfig("branding_website", clipBrandingField(*req.Website, brandingMaxWebsiteLen))
	}
	if req.AccentColor != nil {
		s.db.SetConfig("branding_accent_color", strings.TrimSpace(*req.AccentColor))
	}
	if req.SupportContact != nil {
		s.db.SetConfig("branding_support_contact", clipBrandingField(*req.SupportContact, brandingMaxFieldLen))
	}
	if req.Colors != nil {
		cleaned := make(map[string]string, len(req.Colors))
		for k, v := range req.Colors {
			k = clipBrandingField(k, 64)
			v = clipBrandingField(v, 64)
			if k == "" {
				continue
			}
			cleaned[k] = v
		}
		if data, err := json.Marshal(cleaned); err == nil {
			s.db.SetConfig("branding_colors", string(data))
		}
	}
	if req.ClearLogo != nil && *req.ClearLogo {
		_ = s.db.DeleteConfig("branding_logo")
	} else if req.Logo != nil {
		if req.Logo.DataBase64 == "" && req.Logo.URL == "" {
			_ = s.db.DeleteConfig("branding_logo")
		} else if data, err := json.Marshal(req.Logo); err == nil {
			s.db.SetConfig("branding_logo", string(data))
		}
	}

	if clearIcon || (req.Icon != nil && req.Icon.DataBase64 == "") {
		_ = s.db.DeleteConfig("branding_icon")
	} else if req.Icon != nil {
		if data, err := json.Marshal(req.Icon); err == nil {
			s.db.SetConfig("branding_icon", string(data))
		}
	}

	revision := strconv.FormatInt(time.Now().UnixMilli(), 10)
	s.db.SetConfig("branding_revision", revision)

	if s.auditLog != nil {
		s.auditLog.Log("branding_updated", s.eventActor(r), "branding", nil)
	}

	// The answer is what is stored now, which is what the editor shows
	cfg := s.storedBrandingConfig()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success":  true,
		"revision": revision,
		"branding": cfg,
	})
}

// handleGetStoredBranding returns the client branding as it is stored,
// whatever the branding mode, for the settings page. Admin only.
// GET /api/branding/stored
func (s *Server) handleGetStoredBranding(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.storedBrandingConfig())
}

// ---------------------------------------------------------------------------
//  Device enrollment — a NeoDesk app registers itself
// ---------------------------------------------------------------------------

// EnrollmentRequest is sent by a NeoDesk app on first connect.
type EnrollmentRequest struct {
	DeviceID   string `json:"device_id"`
	UUID       string `json:"uuid"`
	Hostname   string `json:"hostname"`
	Platform   string `json:"platform"`
	Version    string `json:"version"`
	DeviceType string `json:"device_type,omitempty"` // "neodesk", "rustdesk", "os_agent", etc.
	BundleID   string `json:"bundle_id,omitempty"`
	Tags       string `json:"tags,omitempty"` // comma-separated enrollment metadata
	PublicKey  string `json:"public_key,omitempty"`
	Token      string `json:"token,omitempty"` // Optional enrollment credential, POST body only
	// Group is a folder (device group) by id or name. It counts only when
	// a valid enrollment token admits the device, and the token's own
	// folder wins over it (enrollment_placement.go).
	Group string `json:"group,omitempty"`
	// Admission is the one-time admission of a quick support session
	// (companion_admission.go): it admits one device in managed and locked
	// mode without a join request.
	Admission string `json:"admission,omitempty"`
	// RendezvousPK is the key the peer row binds for the signal server, set
	// only by a deploy (device_deploy.go) and by the approval of a computer
	// whose key registration the ID server noted (approvedIdentity), never
	// from a request body.
	RendezvousPK []byte `json:"-"`
	// decided says that an administrator decides about a waiting computer,
	// which is no contact with it.
	decided bool
}

// EnrollmentResponse is returned to the app.
type EnrollmentResponse struct {
	Status            string          `json:"status"` // approved, pending, rejected
	DeviceID          string          `json:"device_id"`
	DeviceToken       string          `json:"device_token,omitempty"`
	ServerTime        int64           `json:"server_time"`
	SyncMode          string          `json:"sync_mode,omitempty"`        // silent, standard, turbo
	DisplayName       string          `json:"display_name,omitempty"`     // Operator-assigned name
	Branding          *BrandingConfig `json:"branding,omitempty"`         // Inline branding
	ServerKey         string          `json:"server_key,omitempty"`       // Ed25519 public key (base64)
	HeartbeatSec      int             `json:"heartbeat_interval_seconds"` // Heartbeat interval
	Message           string          `json:"message,omitempty"`          // Human-readable message
	Error             string          `json:"error,omitempty"`
	SuggestedDeviceID string          `json:"suggested_device_id,omitempty"`
}

// enrollmentFieldCaps are the longest values the enrollment routes take,
// in bytes.
var enrollmentFieldCaps = []struct {
	name string
	max  int
	get  func(*EnrollmentRequest) string
}{
	{"uuid", 256, func(r *EnrollmentRequest) string { return r.UUID }},
	{"hostname", 255, func(r *EnrollmentRequest) string { return r.Hostname }},
	{"platform", 64, func(r *EnrollmentRequest) string { return r.Platform }},
	{"version", 64, func(r *EnrollmentRequest) string { return r.Version }},
	{"device_type", 32, func(r *EnrollmentRequest) string { return r.DeviceType }},
	{"bundle_id", 255, func(r *EnrollmentRequest) string { return r.BundleID }},
	{"tags", 1024, func(r *EnrollmentRequest) string { return r.Tags }},
	{"public_key", 512, func(r *EnrollmentRequest) string { return r.PublicKey }},
	{"token", 512, func(r *EnrollmentRequest) string { return r.Token }},
	{"group", enrollmentGroupMax, func(r *EnrollmentRequest) string { return r.Group }},
	{"admission", 128, func(r *EnrollmentRequest) string { return r.Admission }},
}

// checkEnrollmentFields answers why an enrollment request is refused
// before anything is read or stored for it, "" when it is not: the device
// id must have one of the forms the device layer uses, and no field may be
// longer than its cap.
func checkEnrollmentFields(req *EnrollmentRequest) string {
	if req.DeviceID == "" {
		return "device_id is required"
	}
	if !cdapDeviceIDRegexp.MatchString(req.DeviceID) {
		return "invalid device_id"
	}
	for _, field := range enrollmentFieldCaps {
		if len(field.get(req)) > field.max {
			return field.name + " is too long"
		}
	}
	return ""
}

// handleDeviceRegister handles a NeoDesk app's self-registration.
// POST /api/devices/register
//
// In "open" mode: device is immediately approved.
// In "managed" mode: device is placed in pending state until operator approves.
// In "locked" mode: device needs a valid enrollment token.
func (s *Server) handleDeviceRegister(w http.ResponseWriter, r *http.Request) {
	var req EnrollmentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	if reason := checkEnrollmentFields(&req); reason != "" {
		http.Error(w, reason, http.StatusBadRequest)
		return
	}
	if req.PublicKey != "" {
		if _, err := canonicalizeDevicePublicKey(req.PublicKey); err != nil {
			http.Error(w, "invalid public_key", http.StatusBadRequest)
			return
		}
	}
	if isCompanionEnrollment(&req) {
		// A Companion is a pre-configured passive endpoint. Unlike generic
		// open enrollment, it must prove possession of its installation key
		// before it can reserve a device ID, enter the pending queue, or bind
		// bundle metadata. This prevents a public endpoint from being used to
		// pre-register somebody else's Companion identity.
		if strings.TrimSpace(req.UUID) == "" ||
			strings.TrimSpace(req.BundleID) == "" ||
			strings.TrimSpace(req.PublicKey) == "" {
			resp := EnrollmentResponse{
				Status:   "rejected",
				DeviceID: req.DeviceID,
				Message:  "NeoDesk Companion enrollment requires uuid, bundle_id, and public_key",
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(resp)
			return
		}
		if err := s.verifyEnrollmentDeviceProof(r, req.DeviceID, req.PublicKey); err != nil {
			resp := EnrollmentResponse{
				Status:   "rejected",
				DeviceID: req.DeviceID,
				Message:  "valid NeoDesk Companion installation proof is required",
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			json.NewEncoder(w).Encode(resp)
			return
		}
		// Proof nonce is consumed above; mark the request so later token-issue
		// authorization does not treat the same headers as a replay.
		r = withEnrollmentProofVerified(r, req.DeviceID)
	}

	clientIP := s.remoteIP(r)
	mode := s.cfg.EnrollmentMode
	if mode == "" {
		mode = "open"
	}

	// Enrollment decisions and lifecycle blocks take precedence over an
	// existing peer row. In particular, reject+ban creates a peer solely to
	// retain audit metadata, so checking it after the existing-peer fast path
	// would incorrectly approve that device and could reissue a credential.
	refusal, err := s.keptOut(req.DeviceID)
	if err != nil {
		enrollmentUnchecked(w, req.DeviceID, err)
		return
	}
	if refusal != "" {
		resp := EnrollmentResponse{
			Status:   "rejected",
			DeviceID: req.DeviceID,
			Message:  refusal,
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(resp)
		return
	}

	// Check if device already exists (re-registration = always approve)
	existing, err := s.db.GetPeer(req.DeviceID)
	if err != nil {
		enrollmentUnchecked(w, req.DeviceID, err)
		return
	}
	if existing != nil {
		if req.UUID != "" && existing.UUID != "" && !sameDeviceUUID(existing.UUID, req.UUID) {
			resp := EnrollmentResponse{
				Status:            "rejected",
				DeviceID:          req.DeviceID,
				Error:             "identity_conflict",
				Message:           "Device ID is already registered to a different machine",
				SuggestedDeviceID: suggestAlternateDeviceID(req.DeviceID),
				ServerTime:        time.Now().UnixMilli(),
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(resp)
			return
		}
		// An already-enrolled device must never be allowed to replace its
		// public key through an unauthenticated re-registration request.
		var boundKeyErr error
		if req.PublicKey != "" {
			incomingCanonical, _ := canonicalizeDevicePublicKey(req.PublicKey)
			if bound, err := s.loadNdMgmtPublicKey(req.DeviceID); err == nil {
				boundCanonical := base64.StdEncoding.EncodeToString(bound)
				if incomingCanonical != boundCanonical {
					http.Error(w, "public_key does not match enrolled device identity", http.StatusForbidden)
					return
				}
			} else {
				boundKeyErr = err
			}
		} else {
			_, boundKeyErr = s.loadNdMgmtPublicKey(req.DeviceID)
		}
		if errors.Is(boundKeyErr, errDeviceKeyUnread) {
			enrollmentUnchecked(w, req.DeviceID, boundKeyErr)
			return
		}
		if isCompanionEnrollment(&req) {
			bundleID := normalizeEnrollmentBundleID(req.BundleID)
			boundBundleID, _ := s.db.GetConfig(deviceBundleIDPrefix + req.DeviceID)
			boundBundleID = normalizeEnrollmentBundleID(boundBundleID)
			if boundBundleID != "" && boundBundleID != bundleID {
				http.Error(w, "bundle_id does not match enrolled device", http.StatusForbidden)
				return
			}
			if boundBundleID == "" {
				if err := s.db.SetConfig(deviceBundleIDPrefix+req.DeviceID, bundleID); err != nil {
					http.Error(w, "failed to bind NeoDesk Companion bundle", http.StatusInternalServerError)
					return
				}
			}
		}

		// Device already known — return approved with current config
		syncMode, _ := s.db.GetConfig("device_sync_mode_" + req.DeviceID)
		if syncMode == "" {
			syncMode = "standard"
		}
		displayName, _ := s.db.GetConfig("device_display_name_" + req.DeviceID)

		resp := s.buildEnrollmentResponse("approved", req.DeviceID, syncMode, displayName)
		// Reissuing a token is privileged: require either the existing
		// device-bound credential or a replay-protected proof of possession of
		// the key already bound to this device. A UUID alone is metadata, not a
		// secret, and must never authorize token recovery.
		hasBoundCredential := s.hasEnrollmentCredential(
			req.DeviceID,
			enrollmentTokenCandidates(r, req.Token),
			true,
		)
		authorized := s.authorizeEnrollmentTokenIssue(r, req.DeviceID, req.PublicKey, req.Token, true)
		if authorized {
			// A legacy device can attach a management key only after proving
			// possession of a bound device token. Without that credential,
			// accepting a new key here would let an attacker seize the identity.
			if boundKeyErr != nil && req.PublicKey != "" {
				if err := s.storeNdMgmtPublicKey(req.DeviceID, req.PublicKey); err != nil {
					log.Printf("[API] Failed to bind public key for %s: %v", req.DeviceID, err)
				}
			}
			// A normal authenticated refresh must not rotate/re-emit a usable
			// device token. Only recovery with proof but without an active
			// bound credential gets a replacement.
			if !hasBoundCredential {
				if token, err := s.issueEnrollmentDeviceToken(req.DeviceID); err == nil {
					resp.DeviceToken = token
					log.Printf("[API] Re-issued enrollment device token for %s (len=%d)", req.DeviceID, len(token))
				} else {
					log.Printf("[API] Failed to re-issue enrollment device token for %s: %v", req.DeviceID, err)
				}
			}
		} else {
			resp.Message = "Device identity proof is required to issue a device token"
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
		return
	}

	// An ID that another device gave up is handed out again only by an
	// administrator. The check sits at each point a device would be admitted
	// below (createPeerFromEnrollment refuses it with ErrPeerIDFormer), so the
	// mode's own refusal — a locked device without a token, an invalid token —
	// comes first. A former ID always waits for approval, in every mode, the
	// same computer too, until an administrator hands it back.

	switch mode {
	case "open":
		// A valid enrollment token admits the device as in the other modes,
		// so it lands in the token's folder and organization. Any other
		// token changes nothing here: open mode takes the device anyway.
		if token := strings.TrimSpace(req.Token); token != "" {
			ok, deviceToken, refusal := s.admitByEnrollmentToken(&req, token, clientIP, "open")
			if ok {
				resp := s.buildEnrollmentResponse("approved", req.DeviceID, "standard", "")
				resp.DeviceToken = deviceToken
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(resp)
				return
			}
			// An ID another device had waits for approval, even with a token.
			if refusal == enrollmentFormerWaits {
				s.enqueueWaiting(w, &req, clientIP)
				return
			}
			// Admitted without its token now, the device would stay out of
			// the token's folder and organization
			if refusal == enrollmentUncheckedCode {
				s.refuseEnrollmentToken(w, &req, refusal, clientIP, "open")
				return
			}
		}
		place, err := s.enrollmentPlaceOf(nil, &req)
		if err != nil {
			enrollmentUnchecked(w, req.DeviceID, err)
			return
		}
		req.Tags = place.tags
		// Auto-approve: create peer immediately, unless the ID is one another
		// device had — then it waits for approval like any other new device.
		if err := s.createPeerFromEnrollment(&req, clientIP, true, false); errors.Is(err, db.ErrPeerIDFormer) {
			s.enqueueWaiting(w, &req, clientIP)
			return
		} else if err != nil {
			http.Error(w, "Failed to enroll device", http.StatusInternalServerError)
			return
		}
		resp := s.buildEnrollmentResponse("approved", req.DeviceID, "standard", "")
		// Open mode admits a new device, but it does not make an unauthenticated
		// request eligible to receive a reusable device credential. The first
		// request can prove possession of its supplied key; a later status poll
		// can use that now-bound key if the first request did not include proof.
		if s.authorizeEnrollmentTokenIssue(r, req.DeviceID, req.PublicKey, req.Token, false) {
			if token, err := s.issueEnrollmentDeviceToken(req.DeviceID); err == nil {
				resp.DeviceToken = token
			} else {
				log.Printf("[API] Failed to auto-issue enrollment device token for %s: %v", req.DeviceID, err)
			}
		} else {
			resp.Message = "Device identity proof is required to issue a device token"
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)

		if s.auditLog != nil {
			s.auditLog.Log("device_enrolled", clientIP, req.DeviceID, place.note(map[string]string{
				"mode": "open", "hostname": req.Hostname,
			}))
		}

	case "managed":
		// Managed mode keeps the operator-approval queue, but a device holding a
		// valid enrollment token must not wait in it: the token *is* the
		// admission decision, issued by that same operator. Before this check a
		// token-bearing device was queued as "pending" and never became online,
		// which made unattended installs (Docker images, MDM scripts) impossible
		// in the most common enrollment mode.
		if token := strings.TrimSpace(req.Token); token != "" {
			ok, deviceToken, refusal := s.admitByEnrollmentToken(&req, token, clientIP, "managed")
			if ok {
				resp := s.buildEnrollmentResponse("approved", req.DeviceID, "standard", "")
				resp.DeviceToken = deviceToken
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(resp)
				return
			}
			if refusal == enrollmentFormerWaits {
				s.enqueueWaiting(w, &req, clientIP)
				return
			}
			if refusal != "" {
				s.refuseEnrollmentToken(w, &req, refusal, clientIP, "managed")
				return
			}
			// An invalid token is not silently downgraded to the queue: that
			// answer would look like success ("waiting for approval") while the
			// real problem — a wrong or expired token — stayed invisible.
			resp := EnrollmentResponse{
				Status:     "rejected",
				DeviceID:   req.DeviceID,
				Error:      "enrollment_token_rejected",
				Message:    "The enrollment token is invalid, expired, or already bound to another device",
				ServerTime: time.Now().UnixMilli(),
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			json.NewEncoder(w).Encode(resp)
			if s.auditLog != nil {
				s.auditLog.Log(audit.ActionPeerRegistrationRejected, clientIP, req.DeviceID, map[string]string{
					"reason": "enrollment_token_rejected",
					"stage":  "register",
					"mode":   "managed",
				})
			}
			return
		}
		if admission := strings.TrimSpace(req.Admission); admission != "" {
			s.answerAdmission(w, &req, admission, clientIP, "managed")
			return
		}
		// Each Companion installation registers without a shared bundle token.
		// Operator approval issues a unique device_token per device.
		s.enqueueWaiting(w, &req, clientIP)

	case "locked":
		// Only allow enrollment with a valid token
		if req.Token != "" {
			ok, deviceToken, refusal := s.admitByEnrollmentToken(&req, req.Token, clientIP, "locked")
			if ok {
				resp := s.buildEnrollmentResponse("approved", req.DeviceID, "standard", "")
				resp.DeviceToken = deviceToken
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(resp)
				return
			}
			if refusal == enrollmentFormerWaits {
				s.enqueueWaiting(w, &req, clientIP)
				return
			}
			if refusal != "" {
				s.refuseEnrollmentToken(w, &req, refusal, clientIP, "locked")
				return
			}
		}

		if admission := strings.TrimSpace(req.Admission); admission != "" && strings.TrimSpace(req.Token) == "" {
			s.answerAdmission(w, &req, admission, clientIP, "locked")
			return
		}

		resp := EnrollmentResponse{
			Status:   "rejected",
			DeviceID: req.DeviceID,
			Message:  "Enrollment is locked — a valid token is required",
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(resp)
	}
}

// admitByEnrollmentToken redeems an enrollment token for this device.
//
// Shared by the modes so all apply identical checks:
// the token must exist, be active, be unbound or bound to this exact device, and
// must not be exhausted. A successful redemption creates the peer, binds the
// token, records the use, puts the device where the token says
// (placeEnrolledDevice) and issues the device credential. A rollout token
// goes through admitByRolloutToken instead.
//
// Returns whether admission succeeded, the issued device token, and the
// error code of a refusal the answer names: for a rollout token that admits
// no more computers (rolloutRefusal), enrollmentIDTaken when another
// computer waits under the id (anotherComputerWaits), and
// enrollmentUncheckedCode when the database failed, also for the folder it
// names; "" otherwise.
func (s *Server) admitByEnrollmentToken(req *EnrollmentRequest, rawToken, clientIP, mode string) (bool, string, string) {
	tok, err := s.db.ValidateToken(hashToken(rawToken))
	if err != nil {
		log.Printf("[API] Failed to read the enrollment token of %s: %v", req.DeviceID, err)
		return false, "", enrollmentUncheckedCode
	}
	if tok == nil {
		return false, "", s.rolloutRefusal(hashToken(rawToken))
	}
	if tok.IsRollout() {
		return s.admitByRolloutToken(req, tok, clientIP, mode)
	}
	// A token already bound to a different device cannot admit this one; that
	// is the property that keeps a leaked token from enrolling a second machine.
	if tok.PeerID != "" && tok.PeerID != req.DeviceID {
		return false, "", ""
	}
	// An ID another device had waits for approval before the token is bound to
	// it: otherwise a rejected request would leave the token stuck on an ID
	// nobody may use.
	if former, ferr := s.db.GetFormerPeerID(req.DeviceID); ferr != nil {
		return false, "", enrollmentUncheckedCode
	} else if former != nil {
		return false, "", enrollmentFormerWaits
	}
	if waits, err := s.anotherComputerWaits(req, tokenName(tok)); err != nil {
		return false, "", enrollmentUncheckedCode
	} else if waits {
		return false, "", enrollmentIDTaken
	}
	place, err := s.enrollmentPlaceOf(tok, req)
	if err != nil {
		log.Printf("[API] Folder %q and tags %q for %s: %v", req.Group, req.Tags, req.DeviceID, err)
		return false, "", enrollmentUncheckedCode
	}
	req.Tags = place.tags
	if tok.Status == db.TokenStatusPending {
		// Of two devices with one new token at once, only the one the token
		// now names goes on
		bound, err := s.bindDeviceToken(tok.TokenHash, req.DeviceID)
		if err != nil {
			log.Printf("[API] Failed to bind token %d to %s: %v", tok.ID, req.DeviceID, err)
			return false, "", enrollmentUncheckedCode
		}
		if !bound {
			return false, "", ""
		}
	}
	if err := s.createPeerFromEnrollment(req, clientIP, true, false); err != nil {
		if errors.Is(err, db.ErrPeerIDFormer) {
			// The token names an ID another device had: it waits for approval
			// and the token is not used up (IncrementTokenUse below is skipped).
			return false, "", enrollmentFormerWaits
		}
		log.Printf("[API] Failed to enroll %s by token: %v", req.DeviceID, err)
		return false, "", notCreatedCode(err)
	}
	// Counted once the device is there: a token for one use still works for
	// its device after a failed try
	_ = s.db.IncrementTokenUse(tok.TokenHash)
	s.placeEnrolledDevice(tok, req.DeviceID, place.folder)
	s.closeAdmittedRequest(req, clientIP, "token:"+tok.Name)
	deviceToken, err := s.issueEnrollmentDeviceToken(req.DeviceID)
	if err != nil {
		// The device is enrolled; without a fresh credential it can still prove
		// itself with the token it already holds.
		log.Printf("[API] Failed to issue device token after token-enroll for %s: %v", req.DeviceID, err)
		deviceToken = rawToken
	}
	if s.auditLog != nil {
		s.auditLog.Log("device_enrolled", clientIP, req.DeviceID, place.note(map[string]string{
			"mode": mode, "method": "token", "hostname": req.Hostname,
		}))
	}
	return true, deviceToken, ""
}

// notCreatedCode is the error code of a registration whose device could not
// be created: none for a removed device, which stays out, else
// enrollmentUncheckedCode, so the computer keeps its token and asks again.
func notCreatedCode(err error) string {
	if errors.Is(err, db.ErrPeerIDSoftDeleted) {
		return ""
	}
	return enrollmentUncheckedCode
}

// bindDeviceToken binds a new token to the device and reports whether the
// token names the device now: also when an earlier or a simultaneous
// request of the same device bound it.
func (s *Server) bindDeviceToken(tokenHash, peerID string) (bool, error) {
	if bound, err := s.db.BindTokenToPeer(tokenHash, peerID); err != nil || bound {
		return bound, err
	}
	tok, err := s.db.GetDeviceTokenByHash(tokenHash)
	if err != nil {
		return false, err
	}
	return tok != nil && tok.PeerID == peerID, nil
}

// closeAdmittedRequest closes the approval request of a device that an
// enrollment token, a rollout token or a quick support admission just
// admitted; actor names it in the approval history. In Managed mode the ID
// server queues a new device as soon as it checks in, which is usually
// before its registration with the token arrives, and it refuses sessions
// to a device whose request is still open (signal
// targetAcceptsInboundSession). The token or admission is the approval, so
// the request goes to the approval history with it as who decided, as with
// a deploy, and the device is reachable at its next key registration.
//
// Only a request of the same computer is closed: one whose uuids (of its
// own request and of the ID server's key registration) and key match the
// registration's (requestQueuedFor). A token registration under the id of
// another computer that waits is refused before anything is admitted
// (anotherComputerWaits), so that computer's request stays for an admin.
// A request that names no uuid or key stays too; the ID server closes it
// once the admitted computer registers its key (signal
// closeAdmittedPendingEnrollment).
func (s *Server) closeAdmittedRequest(req *EnrollmentRequest, clientIP, actor string) {
	deviceID := req.DeviceID
	raw, whose, err := s.waitingRequest(req)
	if err != nil {
		log.Printf("[API] Could not read the approval request of %s after its token admitted it: %v", deviceID, err)
		return
	}
	if whose == queuedForNobody {
		return
	}
	if whose != queuedForThisComputer {
		log.Printf("[API] %s was admitted by %s; its waiting request names no uuid or key, so it stays until the ID server takes the computer's key", deviceID, actor)
		return
	}
	if err := s.db.DeleteConfig(pendingDevicePrefix + deviceID); err != nil {
		log.Printf("[API] Could not close the approval request of %s after its token admitted it: %v", deviceID, err)
		return
	}
	pending := parsePendingEnrollmentMeta(raw)
	if pending.IP == "" {
		pending.IP = clientIP
	}
	s.storeEnrollmentDecision(enrollmentDecision{
		DeviceID:   deviceID,
		UUID:       pending.UUID,
		Hostname:   pending.Hostname,
		Platform:   pending.Platform,
		Version:    pending.Version,
		DeviceType: pending.DeviceType,
		BundleID:   pending.BundleID,
		Tags:       normalizeEnrollmentTags(pending.Tags),
		IP:         pending.IP,
		Status:     "approved",
		DecidedAt:  timeNowISO(),
		CreatedAt:  pending.CreatedAt,
		Actor:      actor,
	})
	if s.eventBus != nil {
		s.eventBus.Publish(events.Event{
			Type: "device_approved",
			Data: map[string]string{"device_id": deviceID, "sync_mode": "standard"},
		})
	}
}

// Whose a waiting join request is, compared with a registration.
type queuedFor int

const (
	// queuedForNobody: no request waits under the id
	queuedForNobody queuedFor = iota
	// queuedForUnknown: the request names neither a uuid nor a key, so
	// it can't tell (the ID server's request before the device sent its
	// key registration)
	queuedForUnknown
	// queuedForThisComputer: every uuid and the key the request names are
	// the registration's
	queuedForThisComputer
	// queuedForAnotherComputer: a uuid or the key the request names is not
	// the registration's
	queuedForAnotherComputer
)

// waitingRequest is the join request that waits under req's id, as it
// stands, and whose it is.
func (s *Server) waitingRequest(req *EnrollmentRequest) (string, queuedFor, error) {
	raw, err := s.db.GetConfig(pendingDevicePrefix + req.DeviceID)
	if err != nil {
		return "", queuedForUnknown, fmt.Errorf("read waiting request: %w", err)
	}
	if raw == "" {
		return "", queuedForNobody, nil
	}
	var queued pendingDeployEntry
	if json.Unmarshal([]byte(raw), &queued) != nil {
		return raw, queuedForUnknown, nil
	}
	return raw, requestQueuedFor(queued, req), nil
}

// requestQueuedFor compares the waiting request queued with the
// registration req: the uuid of the request the API queued, the uuid of
// the ID server's key registration and the key, each where the request
// names one.
func requestQueuedFor(queued pendingDeployEntry, req *EnrollmentRequest) queuedFor {
	storedUUID := strings.TrimSpace(queued.UUID)
	registerUUID := strings.TrimSpace(queued.RegisterUUID)
	key := strings.TrimSpace(queued.PublicKey)
	if storedUUID == "" && registerUUID == "" && key == "" {
		return queuedForUnknown
	}
	sent := strings.TrimSpace(req.UUID)
	if storedUUID != "" && (sent == "" || !sameDeviceUUID(storedUUID, sent) && !db.SameUUID(storedUUID, sent)) {
		return queuedForAnotherComputer
	}
	if registerUUID != "" && (sent == "" || !deployUUIDMatches(registerUUID, []byte(sent))) {
		return queuedForAnotherComputer
	}
	if key != "" {
		want, err1 := canonicalizeDevicePublicKey(key)
		got, err2 := canonicalizeDevicePublicKey(req.PublicKey)
		if err1 != nil || err2 != nil || want != got {
			return queuedForAnotherComputer
		}
	}
	return queuedForThisComputer
}

// enrollmentUnchecked answers a registration the server could not check
// because the database failed. It is no refusal: the computer asks again.
func enrollmentUnchecked(w http.ResponseWriter, deviceID string, err error) {
	log.Printf("[API] Enrollment of %s could not be checked: %v", deviceID, err)
	w.Header().Set("Retry-After", "30")
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{
		"error":   enrollmentUncheckedCode,
		"message": "The server could not check this device right now",
	})
}

// handleDeviceRegisterStatus lets the client poll its enrollment status.
// GET /api/devices/register/status?device_id=X
func (s *Server) handleDeviceRegisterStatus(w http.ResponseWriter, r *http.Request) {
	deviceID := r.URL.Query().Get("device_id")
	if deviceID == "" {
		http.Error(w, "device_id query param required", http.StatusBadRequest)
		return
	}

	// A banned, removed, or explicitly rejected device must not use the
	// otherwise-public status endpoint to obtain an approved response or a
	// replacement token.
	refusal, err := s.keptOut(deviceID)
	if err != nil {
		enrollmentUnchecked(w, deviceID, err)
		return
	}
	if refusal != "" {
		resp := EnrollmentResponse{
			Status:   "rejected",
			DeviceID: deviceID,
			Message:  refusal,
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(resp)
		return
	}

	// Check if approved (exists in peers table)
	peer, err := s.db.GetPeer(deviceID)
	if err != nil {
		enrollmentUnchecked(w, deviceID, err)
		return
	}
	if peer != nil {
		if peer.Banned || peer.Disabled || peer.SoftDeleted {
			resp := EnrollmentResponse{
				Status:     "rejected",
				DeviceID:   deviceID,
				ServerTime: time.Now().UnixMilli(),
				Message:    "Device enrollment is no longer active",
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			json.NewEncoder(w).Encode(resp)
			return
		}
		syncMode, _ := s.db.GetConfig("device_sync_mode_" + deviceID)
		if syncMode == "" {
			syncMode = "standard"
		}
		displayName, _ := s.db.GetConfig("device_display_name_" + deviceID)
		resp := s.buildEnrollmentResponse("approved", deviceID, syncMode, displayName)
		// Status polling remains available for enrollment state, but token
		// issuance requires the device-bound credential or a signed proof.
		hasBoundCredential := s.hasEnrollmentCredential(
			deviceID,
			enrollmentTokenCandidates(r, ""),
			true,
		)
		switch {
		case hasBoundCredential:
			// The device holds a working device token and keeps it.
		case s.authorizeEnrollmentTokenIssue(r, deviceID, "", "", true):
			if token, err := s.issueEnrollmentDeviceToken(deviceID); err == nil {
				resp.DeviceToken = token
			} else {
				log.Printf("[API] Failed to issue enrollment device token on status poll for %s: %v", deviceID, err)
			}
		default:
			resp.Message = "Device identity proof is required to issue a device token"
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
		return
	}

	// Check if pending
	pending, _ := s.db.GetConfig("pending_device_" + deviceID)
	if pending != "" {
		resp := EnrollmentResponse{
			Status:       "pending",
			DeviceID:     deviceID,
			ServerTime:   time.Now().UnixMilli(),
			HeartbeatSec: 5,
			Message:      "Waiting for operator approval",
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
		return
	}

	// Unknown — not registered
	resp := EnrollmentResponse{
		Status:   "unknown",
		DeviceID: deviceID,
		Message:  "Device not found — register first",
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	json.NewEncoder(w).Encode(resp)
}

// ---------------------------------------------------------------------------
//  Enrollment management — operator approval (admin/operator only)
// ---------------------------------------------------------------------------

const (
	enrollmentDecisionPrefix  = "enrollment_decision_"
	rejectedDevicePrefix      = "rejected_device_"
	pendingDevicePrefix       = "pending_device_"
	enrollmentRejectBanReason = "enrollment rejected"
)

// enrollmentDecision is persisted under enrollment_decision_<id> so Approved /
// Rejected filters can show Go enrollment history.
type enrollmentDecision struct {
	DeviceID   string `json:"device_id"`
	UUID       string `json:"uuid,omitempty"`
	Hostname   string `json:"hostname"`
	Platform   string `json:"platform"`
	Version    string `json:"version"`
	DeviceType string `json:"device_type,omitempty"`
	BundleID   string `json:"bundle_id,omitempty"`
	Tags       string `json:"tags,omitempty"`
	IP         string `json:"ip"`
	Status     string `json:"status"` // approved | rejected
	Banned     bool   `json:"banned"`
	DecidedAt  string `json:"decided_at"`
	CreatedAt  string `json:"created_at,omitempty"`
	Actor      string `json:"actor,omitempty"`
}

type pendingEnrollmentMeta struct {
	DeviceID   string `json:"device_id"`
	UUID       string `json:"uuid"`
	Hostname   string `json:"hostname"`
	Platform   string `json:"platform"`
	Version    string `json:"version"`
	DeviceType string `json:"device_type,omitempty"`
	BundleID   string `json:"bundle_id,omitempty"`
	Tags       string `json:"tags,omitempty"`
	PublicKey  string `json:"public_key"`
	IP         string `json:"ip"`
	CreatedAt  string `json:"created_at"`
	Blocked    bool   `json:"blocked,omitempty"`
	// ServiceKey is the fingerprint of the key a Mac's background service
	// waits with, for the list (service_key.go)
	ServiceKey string `json:"service_key,omitempty"`
	// FormerUntil is set, only for an account that may hand the ID on (an
	// unlimited one), when this ID was another device's until it was given up:
	// the time it was given up, so the list can tell the operator "Another
	// device had this ID until <date>" before they approve. Computed at read
	// time, never stored.
	FormerUntil string `json:"former_until,omitempty"`
	// FormerNeedsAdmin is set for an account that may not hand the ID on: it
	// sees only that an administrator has to approve the request, not the date.
	FormerNeedsAdmin bool `json:"former_needs_admin,omitempty"`
}

// parsePendingEnrollmentMeta reads a waiting request. The type of a quick
// support session's device counts as none, since the session makes that
// device itself (admitOnboardDevice).
func parsePendingEnrollmentMeta(raw string) pendingEnrollmentMeta {
	var meta pendingEnrollmentMeta
	if raw == "" {
		return meta
	}
	_ = json.Unmarshal([]byte(raw), &meta)
	if strings.EqualFold(strings.TrimSpace(meta.DeviceType), onboardDeviceType) {
		meta.DeviceType = ""
	}
	return meta
}

func (s *Server) storeEnrollmentDecision(d enrollmentDecision) {
	if d.DeviceID == "" {
		return
	}
	data, err := json.Marshal(d)
	if err != nil {
		log.Printf("[API] storeEnrollmentDecision: marshal failed for %s: %v", d.DeviceID, err)
		return
	}
	if err := s.db.SetConfig(enrollmentDecisionPrefix+d.DeviceID, string(data)); err != nil {
		log.Printf("[API] storeEnrollmentDecision: store failed for %s: %v", d.DeviceID, err)
	}
}

func (s *Server) clearEnrollmentRejectionState(deviceID string) {
	if deviceID == "" || s.db == nil {
		return
	}
	_ = s.db.DeleteConfig(rejectedDevicePrefix + deviceID)
	// Keep approved history; only drop rejection decisions so Filters stay accurate.
	if raw, err := s.db.GetConfig(enrollmentDecisionPrefix + deviceID); err == nil && raw != "" {
		var d enrollmentDecision
		if json.Unmarshal([]byte(raw), &d) == nil && d.Status == "rejected" {
			_ = s.db.DeleteConfig(enrollmentDecisionPrefix + deviceID)
		}
	}
}

// removeEnrollmentRejectAuditPeer permanently removes a peer that existed only
// so Reject & Ban could show among the banned devices. Leaving the row after
// clear/unban would make checkEnrollmentPermission treat the device as already
// enrolled and bypass managed pending approval.
func (s *Server) removeEnrollmentRejectAuditPeer(deviceID string) error {
	if deviceID == "" || s.db == nil {
		return nil
	}
	if s.peers != nil {
		s.peers.Remove(deviceID)
	}
	_ = s.db.DeleteConfig(ndMgmtPublicKeyConfigPref + deviceID)
	_ = s.db.DeleteConfig(deviceBundleIDPrefix + deviceID)
	s.responseDeviceGone(deviceID)
	if err := s.db.HardDeletePeer(deviceID); err != nil {
		log.Printf("[API] removeEnrollmentRejectAuditPeer: HardDeletePeer %s: %v", deviceID, err)
		return err
	}
	s.forgetSecureDeviceState(deviceID)
	return nil
}

// enrollmentRejectAuditPeer reports whether clearing rejection / unban should
// remove the peers row so the device must re-enter the pending queue.
//
// A rejection marker names whether the rejection created the row
// (audit_peer); a device row that existed before is never removed. Markers
// without the field come from before it existed and keep the old rule.
func enrollmentRejectAuditPeer(peerRow *db.Peer, rejectedRaw, decisionRaw string) bool {
	if rejectedRaw != "" {
		var meta struct {
			AuditPeer *bool `json:"audit_peer"`
		}
		if json.Unmarshal([]byte(rejectedRaw), &meta) == nil && meta.AuditPeer != nil {
			return *meta.AuditPeer
		}
	}
	if peerRow != nil && peerRow.BanReason == enrollmentRejectBanReason {
		return true
	}
	if decisionRaw != "" {
		var d enrollmentDecision
		if json.Unmarshal([]byte(decisionRaw), &d) == nil && d.Status == "rejected" && d.Banned {
			return true
		}
	}
	if rejectedRaw != "" {
		var meta struct {
			Banned bool `json:"banned"`
		}
		if json.Unmarshal([]byte(rejectedRaw), &meta) == nil && meta.Banned {
			return true
		}
	}
	return false
}

// handleListPendingDevices returns all pending enrollment requests.
// GET /api/enrollment/pending
func (s *Server) handleListPendingDevices(w http.ResponseWriter, r *http.Request) {
	pending := s.listPendingDevices(s.unlimitedActor(r))

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"devices": pending,
		"count":   len(pending),
	})
}

// handleListEnrollmentHistory returns approved/rejected Go enrollment decisions.
// GET /api/enrollment/history?status=approved|rejected
func (s *Server) handleListEnrollmentHistory(w http.ResponseWriter, r *http.Request) {
	statusFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	if statusFilter != "" && statusFilter != "approved" && statusFilter != "rejected" {
		http.Error(w, "Invalid status (approved, rejected)", http.StatusBadRequest)
		return
	}

	devices := s.listEnrollmentHistory(statusFilter)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"devices": devices,
		"count":   len(devices),
	})
}

func (s *Server) listEnrollmentHistory(statusFilter string) []enrollmentDecision {
	var result []enrollmentDecision
	seen := make(map[string]struct{})
	configs, err := s.db.ListConfigByPrefix(enrollmentDecisionPrefix)
	if err != nil {
		log.Printf("[API] listEnrollmentHistory: %v", err)
	} else {
		for _, cfg := range configs {
			var d enrollmentDecision
			if json.Unmarshal([]byte(cfg.Value), &d) != nil || d.DeviceID == "" {
				continue
			}
			if statusFilter != "" && d.Status != statusFilter {
				continue
			}
			seen[d.DeviceID] = struct{}{}
			result = append(result, d)
		}
	}

	// Legacy builds stored rejected_device_* without enrollment_decision_*.
	// Surface those orphans under Rejected (and All) so operators can Allow re-enroll.
	if statusFilter == "" || statusFilter == "rejected" {
		rejectedConfigs, rerr := s.db.ListConfigByPrefix(rejectedDevicePrefix)
		if rerr != nil {
			log.Printf("[API] listEnrollmentHistory orphans: %v", rerr)
			return result
		}
		for _, cfg := range rejectedConfigs {
			deviceID := strings.TrimPrefix(cfg.Key, rejectedDevicePrefix)
			if deviceID == "" {
				continue
			}
			if _, ok := seen[deviceID]; ok {
				continue
			}
			d := enrollmentDecision{
				DeviceID:  deviceID,
				Status:    "rejected",
				DecidedAt: timeNowISO(),
			}
			var meta pendingEnrollmentMeta
			if json.Unmarshal([]byte(cfg.Value), &meta) == nil {
				if meta.DeviceID != "" {
					d.DeviceID = meta.DeviceID
				}
				d.UUID = meta.UUID
				d.Hostname = meta.Hostname
				d.Platform = meta.Platform
				d.Version = meta.Version
				d.DeviceType = meta.DeviceType
				d.BundleID = meta.BundleID
				d.Tags = meta.Tags
				d.IP = meta.IP
				d.CreatedAt = meta.CreatedAt
				if meta.CreatedAt != "" {
					d.DecidedAt = meta.CreatedAt
				}
			}
			var bannedMeta struct {
				Banned    bool   `json:"banned"`
				DecidedAt string `json:"decided_at"`
			}
			if json.Unmarshal([]byte(cfg.Value), &bannedMeta) == nil {
				d.Banned = bannedMeta.Banned
				if bannedMeta.DecidedAt != "" {
					d.DecidedAt = bannedMeta.DecidedAt
				}
			}
			// Legacy rejects stored {"rejected":true} with no IP — best-effort backfill from peers (#351).
			if d.IP == "" && s.db != nil {
				if peerRow, perr := s.db.GetPeer(d.DeviceID); perr == nil && peerRow != nil && peerRow.IP != "" {
					d.IP = peerRow.IP
					var raw map[string]interface{}
					if json.Unmarshal([]byte(cfg.Value), &raw) != nil || raw == nil {
						raw = map[string]interface{}{"rejected": true}
					}
					raw["ip"] = peerRow.IP
					if enriched, merr := json.Marshal(raw); merr == nil {
						_ = s.db.SetConfig(cfg.Key, string(enriched))
					}
				}
			}
			seen[d.DeviceID] = struct{}{}
			result = append(result, d)
		}
	}
	return result
}

// handleApproveDevice approves a pending enrollment request.
// POST /api/enrollment/approve/{id}
func (s *Server) handleApproveDevice(w http.ResponseWriter, r *http.Request) {
	enrollmentDecisionMu.Lock()
	defer enrollmentDecisionMu.Unlock()
	deviceID := r.PathValue("id")
	if deviceID == "" {
		http.Error(w, "Device ID required", http.StatusBadRequest)
		return
	}

	var req struct {
		DisplayName string `json:"display_name"`
		SyncMode    string `json:"sync_mode"` // silent, standard, turbo
		Tags        string `json:"tags"`      // comma-separated tag list
		// ServiceKey is the fingerprint of the background service's key that
		// is approved with the computer
		ServiceKey string `json:"service_key"`
		// AllowFormerID hands on an ID another device had; without it such an
		// ID returns 409 former_id, as change-id does.
		AllowFormerID bool `json:"allow_former_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	// Validate sync mode
	syncMode := strings.ToLower(req.SyncMode)
	if syncMode == "" {
		syncMode = "standard"
	}
	if syncMode != "silent" && syncMode != "standard" && syncMode != "turbo" {
		http.Error(w, "Invalid sync_mode (silent, standard, turbo)", http.StatusBadRequest)
		return
	}

	// Load pending device data
	pendingJSON, _ := s.db.GetConfig(pendingDevicePrefix + deviceID)
	if pendingJSON == "" {
		http.Error(w, "Device not found in pending list", http.StatusNotFound)
		return
	}

	// Approving hands the ID to the waiting device. An ID another device had is
	// handed on the same way change-id does it: only an unlimited account may go
	// on, and only with allow_former_id. The permission is checked first, so a
	// limited direct-API caller gets a plain 403 without the date; the console
	// calls with the unlimited bridge identity and enforces the signed-in
	// account's scope itself.
	if former, ferr := s.db.GetFormerPeerID(deviceID); ferr != nil {
		writeInternalError(w, ferr, "GetFormerPeerID")
		return
	} else if former != nil {
		if !s.unlimitedActor(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Only a super admin or global admin can approve an ID that another device had"})
			return
		}
		if !req.AllowFormerID {
			writeJSON(w, http.StatusConflict, map[string]string{
				"error": "This ID belonged to another device", "code": "former_id",
				"given_up_at": former.GivenUpAt.String(),
			})
			return
		}
	}

	pending := parsePendingEnrollmentMeta(pendingJSON)
	if pending.DeviceID == "" {
		pending.DeviceID = deviceID
	}
	registeredKey, err := s.approvedIdentity(deviceID, pendingJSON, &pending)
	if err != nil {
		http.Error(w, "Failed to approve device", http.StatusInternalServerError)
		return
	}

	if err := s.serviceKeyWithDevice(deviceID, req.ServiceKey, pending.PublicKey); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}

	// The tags of the approval, else the ones the device enrolled with
	tags := normalizeEnrollmentTags(pending.Tags)
	operatorTags := normalizeEnrollmentTags(req.Tags)
	if operatorTags != "" {
		tags = operatorTags
	}
	if tags != "" && !s.retagOpen(w, r, pending.DeviceID, tags) {
		return
	}

	// Create the peer. A request without a device type only the signal
	// server queued: a stock RustDesk client, which sends no enrollment of
	// its own (a NeoDesk client names its type).
	deviceType := pending.DeviceType
	if strings.TrimSpace(deviceType) == "" {
		deviceType = "rustdesk"
	}
	enrollment := &EnrollmentRequest{
		DeviceID:     pending.DeviceID,
		UUID:         pending.UUID,
		Hostname:     pending.Hostname,
		Platform:     pending.Platform,
		Version:      pending.Version,
		DeviceType:   deviceType,
		BundleID:     pending.BundleID,
		Tags:         pending.Tags,
		PublicKey:    pending.PublicKey,
		RendezvousPK: registeredKey,
		decided:      true,
	}
	if err := s.createPeerFromEnrollment(enrollment, pending.IP, true, true); err != nil {
		http.Error(w, "Failed to approve device", http.StatusInternalServerError)
		return
	}

	// If the ID was previously revoked/blocked, clear the blocklist entry so
	// the approved device can register and come online immediately.
	blockedWas := s.blockedReason(deviceID)
	unblocked := blockedWas != "" && s.blocklist != nil && s.blocklist.UnblockID(deviceID)

	// Store sync mode and display name. If another device had this ID,
	// createPeerFromEnrollment above cleared the former-ID reservation once the
	// approved device took it, so the ID is now given on.
	s.db.SetConfig("device_sync_mode_"+deviceID, syncMode)
	if req.DisplayName != "" {
		s.db.SetConfig("device_display_name_"+deviceID, req.DisplayName)
		// Persist on the peer so Devices list prefers display_name over hostname.
		s.db.UpdatePeerFields(deviceID, map[string]string{
			"display_name": req.DisplayName,
			"note":         req.DisplayName,
		})
	}

	// Preserve enrollment-provided tags unless the approving operator supplied
	// an explicit replacement.
	if operatorTags != "" {
		s.db.UpdatePeerFields(deviceID, map[string]string{"tags": tags})
	}

	// Remove from pending and clear any prior rejection lock.
	s.db.DeleteConfig(pendingDevicePrefix + deviceID)
	s.db.DeleteConfig(rejectedDevicePrefix + deviceID)
	s.noteTokenAdmission(tokenOf(r), deviceID, admittedByApproval)

	actor := actorFromCtx(r)
	if req.ServiceKey != "" {
		if err := s.decideServiceKey(r, deviceID, "approve", req.ServiceKey, actor); err != nil {
			log.Printf("[API] the service's key of %s stays unapproved: %v", deviceID, err)
		}
	}
	s.storeEnrollmentDecision(enrollmentDecision{
		DeviceID:   deviceID,
		UUID:       pending.UUID,
		Hostname:   pending.Hostname,
		Platform:   pending.Platform,
		Version:    pending.Version,
		DeviceType: pending.DeviceType,
		BundleID:   pending.BundleID,
		Tags:       tags,
		IP:         pending.IP,
		Status:     "approved",
		Banned:     false,
		DecidedAt:  timeNowISO(),
		CreatedAt:  pending.CreatedAt,
		Actor:      actor,
	})

	if s.auditLog != nil {
		details := map[string]string{
			"device_id": deviceID, "sync_mode": syncMode, "display_name": req.DisplayName, "tags": tags,
		}
		if unblocked {
			s.auditLog.Log(audit.ActionBlocklistRemove, s.eventActor(r), deviceID, map[string]string{
				"type": "id", "was": blockedWas, "reason": "enrollment_approved",
			})
			details["unblocked"] = blockedWas
		}
		s.auditLog.Log("device_approved", s.eventActor(r), deviceID, details)
	}

	// Emit event for real-time push
	if s.eventBus != nil {
		s.eventBus.Publish(events.Event{
			Type: "device_approved",
			Data: map[string]string{
				"device_id":    deviceID,
				"sync_mode":    syncMode,
				"display_name": req.DisplayName,
			},
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success":   true,
		"device_id": deviceID,
		"sync_mode": syncMode,
	})
}

// handleRejectDevice rejects a pending enrollment request.
// POST /api/enrollment/reject/{id}
func (s *Server) handleRejectDevice(w http.ResponseWriter, r *http.Request) {
	enrollmentDecisionMu.Lock()
	defer enrollmentDecisionMu.Unlock()
	deviceID := r.PathValue("id")
	if deviceID == "" {
		http.Error(w, "Device ID required", http.StatusBadRequest)
		return
	}

	var req struct {
		Ban bool `json:"ban"` // also ban the device so it cannot retry
	}
	// Body is optional; ignore decode errors (empty body = no ban).
	_ = json.NewDecoder(r.Body).Decode(&req)

	// Only a pending request is rejected: an enrolled device is banned or
	// deleted through the device routes, with their permissions.
	pendingJSON, err := s.db.GetConfig(pendingDevicePrefix + deviceID)
	if err != nil {
		writeInternalError(w, err, "GetConfig")
		return
	}
	if pendingJSON == "" {
		http.Error(w, "No pending enrollment for device", http.StatusNotFound)
		return
	}
	pending := parsePendingEnrollmentMeta(pendingJSON)
	if pending.DeviceID == "" {
		pending.DeviceID = deviceID
	}
	existing, err := s.db.GetPeer(deviceID)
	if err != nil {
		log.Printf("[API] handleRejectDevice: GetPeer %s: %v", deviceID, err)
	}

	// Remove from pending
	s.db.DeleteConfig(pendingDevicePrefix + deviceID)
	if existing == nil {
		s.db.DeleteConfig(serviceKeyPrefix + deviceID)
	}

	// Optionally ban so the device shows as banned. A pending request often has
	// no peers row yet, so the ban needs one created first for the audit. That
	// row must not stand on an ID another device had: creating it would both
	// free the reservation and keep the rejected device's key under the ID, so
	// a former ID is left alone and not banned — it already waits for an
	// administrator in every mode, so a ban adds nothing. The check is read
	// here first (the upsert's own refusal stays as the safety net); a read
	// that fails skips the creation too. auditPeer records whether a row was
	// created, so unrejecting removes exactly what the ban added; banned records
	// whether the ban actually happened, so the marker, the history and the
	// audit say what was done, not what was asked.
	auditPeer := false
	banned := false
	if req.Ban {
		banRow := existing != nil
		if existing == nil {
			former, ferr := s.db.GetFormerPeerID(deviceID)
			switch {
			case ferr != nil:
				log.Printf("[API] handleRejectDevice: could not check whether %s is a former ID; not creating an audit peer: %v", deviceID, ferr)
			case former != nil:
				log.Printf("[API] handleRejectDevice: %s belonged to another device; leaving its reservation and not banning", deviceID)
			default:
				if err := s.createPeerFromEnrollment(&EnrollmentRequest{
					DeviceID:   pending.DeviceID,
					UUID:       pending.UUID,
					Hostname:   pending.Hostname,
					Platform:   pending.Platform,
					Version:    pending.Version,
					DeviceType: pending.DeviceType,
					BundleID:   pending.BundleID,
					Tags:       pending.Tags,
					PublicKey:  pending.PublicKey,
					decided:    true,
				}, pending.IP, false, false); err != nil {
					// ErrPeerIDFormer is the safety net if the ID became a former
					// one between the read and here; any error leaves the ban off.
					log.Printf("[API] handleRejectDevice: not banning %s, audit peer not created: %v", deviceID, err)
				} else {
					banRow = true
					auditPeer = true
				}
			}
		}
		if banRow {
			if err := s.db.BanPeer(deviceID, enrollmentRejectBanReason); err != nil {
				log.Printf("[API] handleRejectDevice: failed to ban %s: %v", deviceID, err)
			} else {
				banned = true
				// As in handleBanPeer: only a connected computer was last seen now
				if s.peers != nil && s.peers.Get(deviceID) != nil {
					s.peers.Remove(deviceID)
					_ = s.db.UpdatePeerStatus(deviceID, "OFFLINE", "", "admin")
				} else {
					_ = s.db.BatchUpdatePeerStatus([]string{deviceID}, "OFFLINE", "admin")
				}
			}
		}
	}

	// Store rejection marker with metadata (status poll + history UI).
	rejectedPayload, _ := json.Marshal(map[string]interface{}{
		"rejected":    true,
		"device_id":   deviceID,
		"uuid":        pending.UUID,
		"hostname":    pending.Hostname,
		"platform":    pending.Platform,
		"version":     pending.Version,
		"device_type": pending.DeviceType,
		"bundle_id":   pending.BundleID,
		"tags":        pending.Tags,
		"ip":          pending.IP,
		"created_at":  pending.CreatedAt,
		"banned":      banned,
		"audit_peer":  auditPeer,
		"decided_at":  timeNowISO(),
	})
	s.db.SetConfig(rejectedDevicePrefix+deviceID, string(rejectedPayload))

	actor := actorFromCtx(r)
	s.storeEnrollmentDecision(enrollmentDecision{
		DeviceID:   deviceID,
		UUID:       pending.UUID,
		Hostname:   pending.Hostname,
		Platform:   pending.Platform,
		Version:    pending.Version,
		DeviceType: pending.DeviceType,
		BundleID:   pending.BundleID,
		Tags:       pending.Tags,
		IP:         pending.IP,
		Status:     "rejected",
		Banned:     banned,
		DecidedAt:  timeNowISO(),
		CreatedAt:  pending.CreatedAt,
		Actor:      actor,
	})

	if s.auditLog != nil {
		s.auditLog.Log("device_rejected", s.eventActor(r), deviceID, map[string]string{
			"device_id": deviceID,
			"banned":    strconv.FormatBool(banned),
		})
	}

	if s.eventBus != nil {
		s.eventBus.Publish(events.Event{
			Type: "device_rejected",
			Data: map[string]string{
				"device_id": deviceID,
				"banned":    strconv.FormatBool(banned),
			},
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"success": true, "banned": banned})
}

// handleClearEnrollmentRejection removes the rejection lock so the device can
// re-enter the pending queue. Enrollment-reject audit peers are hard-deleted
// (not merely unbanned) so managed mode cannot treat them as already enrolled.
// With waiting_only=true it leaves a device alone whose row existed before the
// rejection: the console asks so for an account that doesn't see the device.
// POST /api/enrollment/clear-rejection/{id}
func (s *Server) handleClearEnrollmentRejection(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("id")
	if deviceID == "" {
		http.Error(w, "Device ID required", http.StatusBadRequest)
		return
	}

	rejected, _ := s.db.GetConfig(rejectedDevicePrefix + deviceID)
	decisionRaw, _ := s.db.GetConfig(enrollmentDecisionPrefix + deviceID)
	if rejected == "" && decisionRaw == "" {
		http.Error(w, "No enrollment rejection found for device", http.StatusNotFound)
		return
	}

	peerRow, _ := s.db.GetPeer(deviceID)
	removeAudit := enrollmentRejectAuditPeer(peerRow, rejected, decisionRaw)
	if peerRow != nil && !removeAudit {
		if r.URL.Query().Get("waiting_only") == "true" {
			http.Error(w, "The device existed before the rejection", http.StatusForbidden)
			return
		}
		if !s.deviceInScope(w, r, deviceID) {
			return
		}
	}

	s.clearEnrollmentRejectionState(deviceID)

	unbanned := false
	peerRemoved := false
	if removeAudit {
		if err := s.removeEnrollmentRejectAuditPeer(deviceID); err != nil {
			log.Printf("[API] handleClearEnrollmentRejection: remove audit peer %s: %v", deviceID, err)
		} else {
			unbanned = true
			peerRemoved = true
		}
	} else if peerRow != nil && peerRow.Banned && peerRow.BanReason == enrollmentRejectBanReason {
		// A device row that existed before the rejection keeps its row and
		// loses the rejection's ban.
		if err := s.db.UnbanPeer(deviceID); err != nil {
			log.Printf("[API] handleClearEnrollmentRejection: unban %s: %v", deviceID, err)
		} else {
			unbanned = true
		}
	}

	if s.auditLog != nil {
		s.auditLog.Log("enrollment_rejection_cleared", s.eventActor(r), deviceID, map[string]string{
			"device_id":    deviceID,
			"unbanned":     strconv.FormatBool(unbanned),
			"peer_removed": strconv.FormatBool(peerRemoved),
		})
	}

	if s.eventBus != nil {
		s.eventBus.Publish(events.Event{
			Type: "enrollment_rejection_cleared",
			Data: map[string]string{
				"device_id":    deviceID,
				"unbanned":     strconv.FormatBool(unbanned),
				"peer_removed": strconv.FormatBool(peerRemoved),
			},
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success":      true,
		"device_id":    deviceID,
		"unbanned":     unbanned,
		"peer_removed": peerRemoved,
	})
}

// ---------------------------------------------------------------------------
//  Internal helpers
// ---------------------------------------------------------------------------

func (s *Server) buildEnrollmentResponse(status, deviceID, syncMode, displayName string) EnrollmentResponse {
	resp := EnrollmentResponse{
		Status:       status,
		DeviceID:     deviceID,
		ServerTime:   time.Now().UnixMilli(),
		SyncMode:     syncMode,
		DisplayName:  displayName,
		HeartbeatSec: 15,
	}

	// Inline branding (same source as GET /api/branding)
	branding := s.loadBrandingConfig()
	resp.Branding = &branding

	// Server public key
	if s.keyPair != nil {
		resp.ServerKey = s.keyPair.PublicKeyBase64()
	}

	return resp
}

func (s *Server) issueEnrollmentDeviceToken(deviceID string) (string, error) {
	plainToken, err := generateSecureToken(32)
	if err != nil {
		return "", err
	}

	token := &db.DeviceToken{
		Token:     plainToken,
		TokenHash: hashToken(plainToken),
		Name:      "Auto-" + deviceID,
		PeerID:    deviceID,
		Status:    db.TokenStatusActive,
		MaxUses:   0,
		UseCount:  0,
		CreatedBy: db.DeviceCredentialCreator,
		Note:      "Auto-issued during device enrollment",
	}

	if err := s.db.CreateDeviceToken(token); err != nil {
		return "", err
	}
	// A new token for the device ends the device tokens it had, here and
	// in the console.
	if err := s.db.EndDeviceTokensExcept(deviceID, token.ID); err != nil {
		if revokeErr := s.db.RevokeDeviceToken(token.ID); revokeErr != nil {
			err = errors.Join(err, revokeErr)
		}
		return "", fmt.Errorf("end the earlier device tokens of %s: %w", deviceID, err)
	}
	s.credentialsEnded(deviceID)
	// An app keeps the token of one server, so one that asks for another was
	// with a different server or lost what it had
	s.resendFleetResources(deviceID)

	return plainToken, nil
}

// createPeerFromEnrollment makes or updates the device's peer row. takeFormerID
// is set only by an administrator's approval: then an ID another device gave up
// is taken and its reservation cleared (UpsertPeerTakingID). For every other
// caller, an enrollment under a former ID is refused with ErrPeerIDFormer, in
// UpsertPeer's own write, and the caller turns that into a "waiting" answer.
func (s *Server) createPeerFromEnrollment(req *EnrollmentRequest, clientIP string, resetSecureState, takeFormerID bool) error {
	if req == nil || req.DeviceID == "" {
		return fmt.Errorf("device enrollment requires a device ID")
	}
	fresh := false
	if resetSecureState {
		state, err := s.db.GetPeerIDState(req.DeviceID)
		if err != nil {
			return fmt.Errorf("check device ID state: %w", err)
		}
		switch state {
		case db.PeerIDMissing:
			fresh = true
			// Only an authorized fresh enrollment may clear an orphaned
			// sequence. Never infer key rotation from a PK mismatch.
			if err := s.resetSecureDeviceState(req.DeviceID); err != nil {
				return err
			}
		case db.PeerIDSoftDeleted:
			return db.ErrPeerIDSoftDeleted
		case db.PeerIDFormer:
			// Refuse early unless this is an approval; UpsertPeerTakingID below
			// clears the reservation for an approval.
			if !takeFormerID {
				return db.ErrPeerIDFormer
			}
			fresh = true
			if err := s.resetSecureDeviceState(req.DeviceID); err != nil {
				return err
			}
		}
	}

	devType := strings.TrimSpace(req.DeviceType)
	if devType == "" {
		devType = "neodesk"
	}
	tags := normalizeEnrollmentTags(req.Tags)

	// An ID that enrolls again proves its security chip again
	if err := NewDeviceProofs(s.db).RequireFreshProof(req.DeviceID); err != nil {
		return fmt.Errorf("ask the device for a fresh proof of its chip: %w", err)
	}

	// The key goes first: the ID server refuses a device whose key it doesn't
	// find here, while a try without a device can be made again. That one then
	// replaces the key or, bringing none, removes it.
	if req.PublicKey != "" {
		if err := s.storeNdMgmtPublicKey(req.DeviceID, req.PublicKey); err != nil {
			return fmt.Errorf("store the key of the device: %w", err)
		}
	} else if fresh {
		if err := s.db.DeleteConfig(ndMgmtPublicKeyConfigPref + req.DeviceID); err != nil {
			return fmt.Errorf("remove an earlier key of the device: %w", err)
		}
	}
	// Only a registration or a heartbeat makes a device online. Until then a
	// new one is offline, and a known one is what it was.
	known, err := s.db.GetPeer(req.DeviceID)
	if err != nil {
		return fmt.Errorf("load device: %w", err)
	}
	status, seen := "OFFLINE", httpx.Time{}
	if known != nil && (req.decided || s.chatPeerOnline(known)) {
		status = known.Status
	}
	if !req.decided {
		seen = httpx.TimeOf(time.Now())
		// Notes that a known device had gone, which the upsert doesn't
		s.db.UpdatePeerStatus(req.DeviceID, status, clientIP, "status")
	}
	peerRow := &db.Peer{
		ID:         req.DeviceID,
		UUID:       req.UUID,
		PK:         req.RendezvousPK,
		IP:         clientIP,
		Hostname:   req.Hostname,
		OS:         req.Platform,
		Version:    req.Version,
		DeviceType: devType,
		Tags:       tags,
		Status:     status,
		LastOnline: seen,
	}
	upsert := s.db.UpsertPeer
	if takeFormerID {
		upsert = s.db.UpsertPeerTakingID
	}
	if err := upsert(peerRow); err != nil {
		if fresh && req.PublicKey != "" {
			if derr := s.db.DeleteConfig(ndMgmtPublicKeyConfigPref + req.DeviceID); derr != nil {
				log.Printf("[API] The key of %s stays although the device wasn't created: %v", req.DeviceID, derr)
			}
		}
		return fmt.Errorf("create enrolled peer: %w", err)
	}

	// Update sysinfo fields separately (handles non-empty check)
	if req.Hostname != "" || req.Platform != "" || req.Version != "" {
		s.db.UpdatePeerSysinfo(req.DeviceID, req.Hostname, req.Platform, req.Version)
	}

	// Persist metadata via UpdatePeerFields so both SQLite and PostgreSQL
	// retain it when the peer row already existed.
	fields := map[string]string{"device_type": devType}
	if tags != "" {
		fields["tags"] = tags
	}
	s.db.UpdatePeerFields(req.DeviceID, fields)

	if bundleID := normalizeEnrollmentBundleID(req.BundleID); bundleID != "" {
		if err := s.db.SetConfig(deviceBundleIDPrefix+req.DeviceID, bundleID); err != nil {
			log.Printf("[API] Failed to persist bundle ID for %s: %v", req.DeviceID, err)
		}
	}

	return nil
}

const deviceBundleIDPrefix = "device_bundle_id_"

func normalizeEnrollmentBundleID(raw string) string {
	bundleID := strings.TrimSpace(raw)
	if len(bundleID) > 128 {
		return bundleID[:128]
	}
	return bundleID
}

func isCompanionEnrollment(req *EnrollmentRequest) bool {
	if req == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(req.DeviceType)) {
	case "os_agent", "support-agent", "support_agent", "companion", "neodesk-companion":
		return true
	}
	for _, tag := range strings.FieldsFunc(strings.ToLower(req.Tags), func(r rune) bool {
		return r == ',' || r == ';' || r == '|' || r == ' ' || r == '\t' || r == '\n'
	}) {
		if tag == "support-agent" || tag == "support_agent" || tag == "companion" || tag == "neodesk-companion" {
			return true
		}
	}
	return false
}

// defaultMaxWaitingDevices is how many computers can wait for approval at once.
// Anyone who reaches the server can ask, and nothing ends the wait but a
// decision. The signal server stops at the same number.
const defaultMaxWaitingDevices = 1000

// errWaitingFull refuses a new computer while that many wait. One that waits
// already keeps its place.
var errWaitingFull = errors.New("enrollment_queue_full")

// errWaitingUnread is a list of waiting computers the database could not
// give: nothing was queued, and the computer can ask again.
var errWaitingUnread = errors.New("the waiting computers could not be read")

// enqueueWaiting places a device in the operator-approval queue and answers it
// with the standard "waiting for approval" response. A plain managed-mode
// device and a device that asked for a former ID take the very same path, so
// neither can tell from the answer why it waits.
func (s *Server) enqueueWaiting(w http.ResponseWriter, req *EnrollmentRequest, clientIP string) {
	news, err := s.storePendingDevice(req, clientIP)
	if errors.Is(err, errWaitingFull) {
		// Not "rejected": the computer asks again by itself
		w.Header().Set("Retry-After", "300")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error":   errWaitingFull.Error(),
			"message": "Too many computers wait for approval on this server",
		})
		return
	} else if errors.Is(err, errWaitingUnread) {
		enrollmentUnchecked(w, req.DeviceID, err)
		return
	} else if err != nil {
		resp := EnrollmentResponse{
			Status:            "rejected",
			DeviceID:          req.DeviceID,
			Error:             "identity_conflict",
			Message:           "Device ID is already pending for a different machine",
			SuggestedDeviceID: suggestAlternateDeviceID(req.DeviceID),
			ServerTime:        time.Now().UnixMilli(),
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(resp)
		return
	}
	resp := EnrollmentResponse{
		Status:       "pending",
		DeviceID:     req.DeviceID,
		ServerTime:   time.Now().UnixMilli(),
		HeartbeatSec: 5, // Poll faster while pending
		Message:      "Waiting for operator approval",
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(resp)

	if news {
		s.announceWaiting(req, clientIP)
	}
}

// storePendingDevice keeps the first identity submission immutable. Otherwise
// a later unauthenticated retry could replace the public key used to recover a
// token after operator approval. Empty display metadata from an earlier signal
// queue may be enriched when a later HTTP enrollment supplies hostname/os/version
// (changePendingDevice). news says that the request is new, or that its name,
// platform or address is another one now: a waiting computer asks again every
// few seconds, and only that is worth telling (announceWaiting).
func (s *Server) storePendingDevice(req *EnrollmentRequest, clientIP string) (news bool, err error) {
	// Written only over the request that was read: the ID server changes it
	// too. The computer asks again when that fails.
	for range 3 {
		raw, err := s.db.GetConfig(pendingDevicePrefix + req.DeviceID)
		if err != nil {
			return false, fmt.Errorf("%w: %w", errWaitingUnread, err)
		}
		if raw == "" {
			err := s.queuePendingDevice(req, clientIP)
			return err == nil, err
		}
		data, changed, err := changePendingDevice(raw, req, clientIP)
		if err != nil || !changed {
			return false, err
		}
		written, err := s.db.CompareAndSwapConfig(pendingDevicePrefix+req.DeviceID, raw, data)
		if err != nil {
			return false, fmt.Errorf("%w: %w", errWaitingUnread, err)
		}
		if written {
			return shownDiffers(raw, data), nil
		}
	}
	return false, errWaitingUnread
}

// shownDiffers reports whether two states of a waiting request differ in what
// tells people which computer it is.
func shownDiffers(before, after string) bool {
	type shown struct{ Hostname, Platform, IP string }
	var a, b shown
	_ = json.Unmarshal([]byte(before), &a)
	_ = json.Unmarshal([]byte(after), &b)
	return a != b
}

// announceWaiting writes a waiting computer into the server events and
// publishes it.
func (s *Server) announceWaiting(req *EnrollmentRequest, clientIP string) {
	if s.auditLog != nil {
		s.auditLog.Log("device_pending", clientIP, req.DeviceID, map[string]string{
			"hostname": req.Hostname, "platform": req.Platform,
		})
	}
	s.publishWaiting(req, clientIP)
}

// publishWaiting tells the console, which lists the computer and shows a
// message, and the integrations.
func (s *Server) publishWaiting(req *EnrollmentRequest, clientIP string) {
	if s.eventBus != nil {
		s.eventBus.Publish(events.Event{
			Type: events.EventEnrollmentPending,
			Data: map[string]string{
				"device_id": req.DeviceID,
				"hostname":  req.Hostname,
				"platform":  req.Platform,
				"ip":        clientIP,
			},
		})
	}
}

// queuePendingDevice makes the join request of a computer that doesn't wait
// yet.
func (s *Server) queuePendingDevice(req *EnrollmentRequest, clientIP string) error {
	if queued, err := s.db.ListConfigByPrefix(pendingDevicePrefix); err != nil {
		return fmt.Errorf("%w: %w", errWaitingUnread, err)
	} else if len(queued) >= s.maxWaitingDevices {
		return errWaitingFull
	}
	info := pendingEnrollmentMeta{
		DeviceID:   req.DeviceID,
		UUID:       req.UUID,
		Hostname:   req.Hostname,
		Platform:   req.Platform,
		Version:    req.Version,
		DeviceType: strings.TrimSpace(req.DeviceType),
		BundleID:   normalizeEnrollmentBundleID(req.BundleID),
		Tags:       normalizeEnrollmentTags(req.Tags),
		PublicKey:  req.PublicKey,
		IP:         clientIP,
		CreatedAt:  timeNowISO(),
	}
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	return s.db.SetConfig(pendingDevicePrefix+req.DeviceID, string(data))
}

func (s *Server) listPendingDevices(showFormerDate bool) []pendingEnrollmentMeta {
	var result []pendingEnrollmentMeta

	configs, err := s.db.ListConfigByPrefix(pendingDevicePrefix)
	if err != nil {
		log.Printf("[API] listPendingDevices: %v", err)
		return result
	}

	for _, cfg := range configs {
		var info pendingEnrollmentMeta
		if json.Unmarshal([]byte(cfg.Value), &info) == nil {
			id := info.DeviceID
			if id == "" {
				id = strings.TrimPrefix(cfg.Key, pendingDevicePrefix)
			}
			info.Blocked = s.blockedReason(id) != ""
			info.ServiceKey = ""
			if request := s.loadServiceKey(id).Request; request != nil && !request.Refused {
				info.ServiceKey = fingerprintOf(request.Key)
			}
			// An ID another device gave up shows an account that may hand it on
			// when it was given up, so an approval is a knowing one; an account
			// that may not sees only that an administrator has to approve it.
			if former, ferr := s.db.GetFormerPeerID(id); ferr == nil && former != nil {
				if showFormerDate {
					info.FormerUntil = former.GivenUpAt.String()
				} else {
					info.FormerNeedsAdmin = true
				}
			}
			result = append(result, info)
		}
	}
	return result
}

func timeNowISO() string {
	return httpx.ISOTime(time.Now())
}

// normalizeEnrollmentTags cleans a comma-separated tag list: trims whitespace,
// drops empty entries and de-duplicates while preserving order.
func normalizeEnrollmentTags(raw string) string {
	return strings.Join(textlist.Unique(strings.Split(raw, ",")), ",")
}

// handleDeviceSelfAccessPolicy lets an enrolled device say whether it keeps
// a local password. The password itself never leaves the Companion: the
// server keeps only a non-verifier marker for UI/audit status. The rest of
// the access policy (unattended access, schedule, allowed operators) is
// the admin's: the device's unattended_enabled is read and ignored.
// POST /api/devices/self/access-policy
func (s *Server) handleDeviceSelfAccessPolicy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DeviceID          string `json:"device_id"`
		DeviceToken       string `json:"device_token"`
		Password          string `json:"password,omitempty"` // rejected legacy field
		PasswordSet       bool   `json:"password_set"`
		UnattendedEnabled bool   `json:"unattended_enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}
	if body.DeviceID == "" || body.DeviceToken == "" {
		http.Error(w, "device_id and device_token required", http.StatusBadRequest)
		return
	}

	if !s.hasBoundActiveDeviceToken(body.DeviceID, body.DeviceToken) {
		http.Error(w, "invalid device token", http.StatusForbidden)
		return
	}
	if body.Password != "" {
		http.Error(w, "password material must remain on the device", http.StatusBadRequest)
		return
	}

	// The marker is intentionally not a password verifier: relay and CDAP
	// authorization always verify the local secret on the device. Without
	// a local password the marker (and a legacy server-side hash) goes.
	if err := s.db.SetAccessPolicyPasswordMarker(body.DeviceID, body.PasswordSet); err != nil {
		http.Error(w, "failed to save policy", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// suggestAlternateDeviceID returns a collision-safe variant of a peer ID.
func suggestAlternateDeviceID(deviceID string) string {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return ""
	}
	if i := strings.LastIndex(deviceID, "-"); i > 0 {
		suffix := deviceID[i+1:]
		if n, err := strconv.Atoi(suffix); err == nil && n >= 2 {
			return deviceID[:i+1] + strconv.Itoa(n+1)
		}
	}
	return deviceID + "-2"
}
