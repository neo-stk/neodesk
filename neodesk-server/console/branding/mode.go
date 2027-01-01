package branding

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/brandmode"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The branding mode (package brandmode): "neodesk" shows NeoDesk's name,
// logo and colours whatever is stored, "custom" applies what the hoster
// stored. The service keeps two views of the settings:
//
//   - the stored settings (StoredBranding): what the hoster entered, which
//     the settings page edits and an export or a backup carries;
//   - the settings in effect (GetBranding): what every page, mail and
//     client is shown. In NeoDesk mode these are the defaults.
//
// modeNeutral are the settings that are no part of a brand. They apply in
// both modes, and a server that changed only these is not customised.
var modeNeutral = map[string]bool{
	"theme_mode":                true, // light, dark or the visitor's own: all three are NeoDesk's palettes (inEffect for "custom")
	"appearance_schema_version": true,
}

// poweredBySettings are the two stored switches that hid the "Powered by
// NeoDesk" line: on the sign-in page and in the console, and on the public
// download page.
var poweredBySettings = map[string]bool{"show_powered_by": true, "agent_show_powered_by": true}

// customised reports whether stored settings differ from the defaults in
// anything that is part of a brand.
func customised(stored *Object) bool {
	defaults := DefaultBranding()
	for _, key := range defaults.Keys() {
		if modeNeutral[key] {
			continue
		}
		if Stringify(property(stored, key)) != Stringify(property(defaults, key)) {
			return true
		}
	}
	return false
}

// inEffect returns the settings in effect for stored settings in a mode.
// hide is the gate's answer: whether this server may hide the badge.
//
// The theme applies in both modes, but only light, dark and system: the
// custom theme is the hoster's colours, which NeoDesk mode does not apply.
// With it stored, NeoDesk mode shows the default theme, the visitor's own.
// (The stylesheet would lay the empty default colours over the dark
// palette otherwise, and a console with a light custom theme would turn
// dark at the switch to NeoDesk mode.) The stored theme stays, and is back
// with custom mode.
//
// show_powered_by and agent_show_powered_by, the two switches of the "Powered
// by NeoDesk" line, are on in both results: by default in NeoDesk mode,
// where the line is NeoDesk's own version line, and forced in custom mode.
// Only on a server that may hide the badge do the stored switches count in
// custom mode, and they are then passed on as they are stored.
func inEffect(stored *Object, mode string, hide bool) *Object {
	if mode != brandmode.Custom {
		out := DefaultBranding()
		for key := range modeNeutral {
			if value, ok := stored.Get(key); ok {
				out.Set(key, value)
			}
		}
		if normalizeThemeMode(property(out, "theme_mode")) == "custom" {
			out.Set("theme_mode", property(DefaultBranding(), "theme_mode"))
		}
		return out
	}
	if hide {
		return stored
	}
	out := spread(NewObject(), stored)
	for key := range poweredBySettings {
		out.Set(key, "true")
	}
	return out
}

// Mode returns the branding mode: brandmode.NeoDesk or brandmode.Custom.
// Before the first LoadBranding it is NeoDesk.
func (s *Service) Mode() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	switch {
	case s.pinned != "":
		return s.pinned
	case s.mode == "":
		return brandmode.NeoDesk
	}
	return s.mode
}

// Custom reports whether the server runs in custom mode.
func (s *Service) Custom() bool {
	return s.Mode() == brandmode.Custom
}

// PoweredBy reports whether the "Powered by NeoDesk" badge is shown:
// under every mail and on every page a customer sees. It is shown in
// custom mode and never in NeoDesk mode. Only a server that may hide it
// (gate.HidePoweredBy) and has the show_powered_by switch off shows none in
// custom mode.
//
// The line "Powered by NeoDesk <version>" of the console's sidebar and of
// the sign-in page is older than the badge and is not it: it follows
// show_powered_by of the settings in effect, which is on in NeoDesk mode.
func (s *Service) PoweredBy() bool {
	return s.Custom() && s.GetBranding().Text("show_powered_by") != "false"
}

// DownloadPoweredBy is PoweredBy for the public download page, which has
// a switch of its own (agent_show_powered_by).
func (s *Service) DownloadPoweredBy() bool {
	return s.Custom() && s.GetBranding().Text("agent_show_powered_by") != "false"
}

// StoredBranding returns the settings as the hoster stored them, over the
// defaults, whatever the mode: what the settings page edits, and what an
// export and a backup carry. The object is shared and must not be changed.
func (s *Service) StoredBranding() *Object {
	s.mu.RLock()
	stored := s.stored
	s.mu.RUnlock()
	if stored != nil {
		return stored
	}
	return DefaultBranding()
}

// SetMode stores the branding mode and reloads the cache, so the next
// read anywhere shows the other branding. The stored settings stay as they
// are: back in custom mode they apply again. The client branding gets a new
// revision, so the NeoDesk apps fetch it again.
func (s *Service) SetMode(ctx context.Context, mode string) error {
	if !brandmode.Valid(mode) {
		return fmt.Errorf("branding mode %q: must be %s or %s", mode, brandmode.NeoDesk, brandmode.Custom)
	}
	if err := s.writeMode(ctx, mode, true); err != nil {
		return wrap("save the branding mode", err)
	}
	s.LoadBranding(ctx)
	s.changed()
	return nil
}

// DeriveMode sets the mode from what is stored, as the first load after
// an upgrade does: custom when the console's settings or the client
// branding differ from the defaults, NeoDesk otherwise. It returns the
// mode. The restore of a backup that carries settings but no mode calls
// it. A save of the settings never changes the mode: that is the mode
// control of Settings, Branding (SetMode).
func (s *Service) DeriveMode(ctx context.Context) string {
	if s.pinned != "" {
		return s.pinned
	}
	rows, err := getBrandingConfig(ctx, s.opts.DB)
	if err != nil {
		return s.Mode()
	}
	var stored *Object
	if err := try(func() { stored = brandingFromRows(rows, func(string, ...any) {}) }); err != nil {
		return s.Mode()
	}
	mode := s.derivedMode(ctx, stored)
	if current, found, err := readMode(ctx, s.opts.DB); err == nil && found && current == mode {
		return mode
	}
	if err := s.writeMode(ctx, mode, false); err != nil {
		s.opts.Logf("[Branding] Failed to store the branding mode: %v", err)
	}
	s.LoadBranding(ctx)
	return mode
}

// derivedMode is the mode of a server that has none stored: custom when
// its stored branding, in either store, differs from the defaults.
func (s *Service) derivedMode(ctx context.Context, stored *Object) string {
	if customised(stored) || clientCustomised(ctx, s.opts.DB) {
		return brandmode.Custom
	}
	return brandmode.NeoDesk
}

// loadMode reads the mode. A server without one gets it now, from what it
// has stored (derivedMode): the upgrade of a server with a branding of its
// own lands in custom mode and looks as before, every other server lands
// in NeoDesk mode.
func (s *Service) loadMode(ctx context.Context, stored *Object) string {
	if s.pinned != "" {
		return s.pinned
	}
	mode, found, err := readMode(ctx, s.opts.DB)
	if err != nil {
		s.opts.Logf("[Branding] Failed to read the branding mode: %v", err)
		return s.derivedMode(ctx, stored)
	}
	if found {
		return mode
	}
	mode = s.derivedMode(ctx, stored)
	if err := s.writeMode(ctx, mode, false); err != nil {
		s.opts.Logf("[Branding] Failed to store the branding mode: %v", err)
	}
	return mode
}

// noConfigTable reports the error of a query on a database that has no
// server_config table: a console database the server never worked on.
func noConfigTable(db *store.DB, err error) bool {
	return err != nil && strings.Contains(err.Error(), db.Pick("no such table", "does not exist"))
}

// readConfig reads one row of server_config. found is false without a
// row, and without the table.
func readConfig(ctx context.Context, db *store.DB, key string) (value string, found bool, err error) {
	var v sql.NullString
	err = db.QueryRow(ctx, `SELECT value FROM server_config WHERE key = ?`, key).Scan(&v)
	switch {
	case err == nil:
		return v.String, true, nil
	case errors.Is(err, sql.ErrNoRows), noConfigTable(db, err):
		return "", false, nil
	}
	return "", false, err
}

// readMode reads the stored mode. A value that is no mode counts as none.
func readMode(ctx context.Context, db *store.DB) (mode string, found bool, err error) {
	value, found, err := readConfig(ctx, db, brandmode.Key)
	if err != nil || !found || !brandmode.Valid(value) {
		return "", false, err
	}
	return value, true, nil
}

// clientCustomised reports whether the client branding in server_config
// differs from its defaults.
func clientCustomised(ctx context.Context, db *store.DB) bool {
	return brandmode.ClientCustomised(func(key string) string {
		value, _, _ := readConfig(ctx, db, key)
		return value
	})
}

// writeMode stores the mode. newRevision gives the client branding a new
// revision too: a switch of the mode does, the mode a server gets at its
// upgrade does not, because nothing changes for its clients.
func (s *Service) writeMode(ctx context.Context, mode string, newRevision bool) error {
	db := s.opts.DB
	create := db.Pick(`CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT NOT NULL DEFAULT '')`)
	if _, err := db.Exec(ctx, create); err != nil {
		return err
	}
	const upsert = `INSERT INTO server_config (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`
	if _, err := db.Exec(ctx, upsert, brandmode.Key, mode); err != nil {
		return err
	}
	if !newRevision {
		return nil
	}
	// The NeoDesk apps compare this revision and fetch the client
	// branding again when it moved
	if _, err := db.Exec(ctx, upsert, "branding_revision", fmt.Sprintf("%d", s.opts.Now().UnixMilli())); err != nil {
		return err
	}
	return nil
}
