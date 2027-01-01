package settingsbackup

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/backup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/stepup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/updater"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
)

// The repair of a damaged database on the Backups page (backup/repair.go).

// repairDelay is how long the restart for a repair waits after its answer.
const repairDelay = 2 * time.Second

type repairTable struct {
	Name string `json:"name"`
	// Label is the console's word for the table, Loss what it means that
	// its rows are gone.
	Label string `json:"label,omitempty"`
	Loss  string `json:"loss,omitempty"`
}

type keptFile struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
}

type repairView struct {
	// Damaged are the tables a repair empties, Index those of which only an
	// index is damaged: they lose nothing.
	Damaged []repairTable `json:"damaged"`
	Index   []repairTable `json:"index"`
	// Refused is why there is no repair here, "" when there is one.
	Refused string `json:"refused"`
	// Emptied are the tables the last repair emptied and no restore filled.
	Emptied []repairTable `json:"emptied"`
	At      *time.Time    `json:"at"`
	// Error is why the last repair changed nothing.
	Error string    `json:"error"`
	Kept  *keptFile `json:"kept_file"`
	// Holding are the backups that stay whatever the number to keep says:
	// the newest ones with the rows of the damaged and the emptied tables.
	Holding []holdingBackup `json:"holding_backups"`
	// Restarts says that the server restarts by itself for the repair.
	Restarts bool          `json:"restarts"`
	StepUp   *stepup.Needs `json:"step_up"`
}

type holdingBackup struct {
	File   string        `json:"file"`
	Tables []repairTable `json:"tables"`
}

// holding names the backups that stay for their rows, of the schedule's
// folder and of those before an update.
func (h *handlers) holding(r *http.Request) []holdingBackup {
	out := []holdingBackup{}
	if lost, err := h.backups.LostRows(); err == nil && len(lost) == 0 {
		return out
	}
	held := map[string][]string{}
	add := func(more map[string][]string, err error) {
		if err != nil {
			h.log.Error("Which backups have to stay:", err)
		}
		maps.Copy(held, more)
	}
	if h.scheduled != nil {
		if schedule, err := h.scheduled.GetConfig(r.Context()); err != nil {
			add(nil, err)
		} else if dir, err := h.scheduled.ResolveDestination(schedule); err != nil {
			add(nil, err)
		} else {
			add(h.backups.HoldersIn(r.Context(), dir))
		}
	}
	if h.d.Updater != nil {
		add(h.d.Updater.HeldBackups(r.Context()))
	}
	for _, path := range slices.Sorted(maps.Keys(held)) {
		out = append(out, holdingBackup{File: path, Tables: repairTables(r, held[path], false)})
	}
	return out
}

// damageCheck reads the whole database once per set of damaged tables the
// server knows of: reading it again finds nothing new.
type damageCheck struct {
	mu     sync.Mutex
	known  string
	damage backup.Damage
	err    error
}

func (c *damageCheck) find(ctx context.Context, path string, known []string) (backup.Damage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := strings.Join(known, ",")
	if c.known != key {
		// It goes on when the page is closed: the next one has the answer
		c.damage, c.err = backup.FindDamage(context.WithoutCancel(ctx), path)
		c.known = key
	}
	return c.damage, c.err
}

// losses are the texts on what it means that a table is emptied.
var losses = map[string]string{
	"audit_log": "backups_page.loss_audit_log", "panel_sessions": "backups_page.loss_sign_ins", "client_sessions": "backups_page.loss_sign_ins",
}

func repairTables(r *http.Request, names []string, withLoss bool) []repairTable {
	out := make([]repairTable, len(names))
	for i, name := range names {
		out[i] = repairTable{Name: name, Label: TableLabel(r, name)}
		if key := losses[name]; withLoss && key != "" {
			out[i].Loss = kit.T(r, key, nil)
		}
	}
	return out
}

// tableWords names tables for a sentence: by the console's word where it has
// one.
func tableWords(r *http.Request, names []string) string {
	words := make([]string, len(names))
	for i, name := range names {
		words[i] = name
		if label := TableLabel(r, name); label != "" {
			words[i] = label
		}
	}
	return strings.Join(words, ", ")
}

func (h *handlers) repairView(r *http.Request) (repairView, error) {
	view := repairView{Damaged: []repairTable{}, Index: []repairTable{}, Emptied: []repairTable{}, Holding: h.holding(r)}
	known := h.d.Store.DamagedTables()
	path := h.backups.DatabaseFile()
	if path == "" {
		if len(known) > 0 {
			view.Damaged = repairTables(r, known, false)
			view.Refused = kit.T(r, "backups_page.repair_postgres", nil)
		}
		return view, nil
	}
	view.Restarts = h.d.Restart != nil && h.d.Restart.Supervised()
	state, err := backup.ReadRepairState(path)
	if err != nil {
		return view, err
	}
	if state != nil {
		view.Emptied, view.Error = repairTables(r, state.Unfilled, false), state.Error
		if !state.At.IsZero() {
			view.At = &state.At
		}
		if state.Kept != "" {
			view.Kept = &keptFile{Path: state.Kept, SizeBytes: backup.DatabaseSize(state.Kept)}
		}
	}
	if len(known) == 0 {
		return view, nil
	}
	damage, err := h.damage.find(r.Context(), path, known)
	if err != nil {
		view.Damaged = repairTables(r, known, false)
		view.Refused = kit.T(r, "backups_page.repair_impossible", kit.Vars("error", errText(err)))
		return view, nil
	}
	view.Damaged, view.Index = repairTables(r, damage.Unreadable, true), repairTables(r, damage.Index, false)
	if refused := backup.RepairRefuses(damage.Unreadable); len(refused) > 0 {
		view.Refused = kit.T(r, "backups_page.repair_refused", kit.Vars("tables", tableWords(r, refused)))
	}
	if h.d.Authn != nil {
		if user := kit.User(r); user != nil {
			if acct, err := h.d.Authn.UserByID(r.Context(), user.ID); err == nil && acct != nil {
				if needs, err := stepup.NeedsOf(r.Context(), h.d.Authn, acct); err == nil {
					view.StepUp = &needs
				}
			}
		}
	}
	return view, nil
}

// getRepair answers GET /api/settings/database/repair: the damaged tables,
// whether a repair is possible, and what the last one left.
func (h *handlers) getRepair(w http.ResponseWriter, r *http.Request) {
	view, err := h.repairView(r)
	if err != nil {
		h.log.Error("Database repair state error:", err)
		h.serverError(w, r)
		return
	}
	kit.OK(w, r, view)
}

// startRepair answers POST /api/settings/database/repair: it asks for the
// repair of the named tables and restarts the server, whose start carries it
// out. The audit entry is written after it, into the log the repair leaves.
func (h *handlers) startRepair(w http.ResponseWriter, r *http.Request) {
	if !h.confirmed(w, r) {
		return
	}
	var in struct {
		Tables []string `json:"tables"`
	}
	_ = kit.Bind(r, &in)
	view, err := h.repairView(r)
	if err != nil {
		h.log.Error("Database repair error:", err)
		h.serverError(w, r)
		return
	}
	if view.Refused != "" {
		kit.FailCode(w, r, http.StatusConflict, view.Refused, "repair_refused")
		return
	}
	if len(view.Damaged)+len(view.Index) == 0 {
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "backups_page.repair_nothing", nil), "nothing_damaged")
		return
	}
	for _, table := range view.Damaged {
		if !slices.Contains(in.Tables, table.Name) {
			kit.FailCode(w, r, http.StatusConflict, kit.T(r, "backups_page.repair_changed", nil), "tables_changed")
			return
		}
	}
	path := h.backups.DatabaseFile()
	var room *backup.ErrRepairNoSpace
	if err := backup.RepairRoom(path, h.free); errors.As(err, &room) {
		kit.FailCode(w, r, http.StatusInsufficientStorage, kit.T(r, "backups_page.repair_no_space",
			kit.Vars("missing", humanize.System(time.UTC).Bytes(room.Missing()), "folder", room.Dir)), "no_space")
		return
	} else if err != nil {
		h.log.Error("Database repair error:", err)
		h.serverError(w, r)
		return
	}
	if err := backup.RequestRepair(path, backup.RepairRequest{Tables: in.Tables, UserID: kit.ActorID(r), IP: kit.ClientIP(r)}); err != nil {
		h.log.Error("Database repair request error:", err)
		h.serverError(w, r)
		return
	}
	h.log.Info("Repair of the database asked for: " + strings.Join(in.Tables, ", "))
	kit.JSON(w, r, http.StatusAccepted, answer{Success: true, Data: view})
	if h.d.Restart != nil {
		h.d.Restart.ExitLater(repairDelay, "Restarting to repair the database")
	}
}

type answer struct {
	Success bool `json:"success"`
	Data    any  `json:"data"`
}

// deleteDamaged answers DELETE /api/settings/database/repair/file: the
// damaged file a repair kept goes.
func (h *handlers) deleteDamaged(w http.ResponseWriter, r *http.Request) {
	path := h.backups.DatabaseFile()
	if path == "" {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "errors.not_found", nil))
		return
	}
	state, err := backup.ReadRepairState(path)
	if err == nil && (state == nil || state.Kept == "") {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "errors.not_found", nil))
		return
	}
	if err == nil {
		err = backup.DeleteDamagedFile(path)
	}
	if err != nil {
		h.log.Error("Delete the damaged database error:", err)
		h.serverError(w, r)
		return
	}
	if err := h.d.LogAction(r, "damaged_database_deleted", state.Kept); err != nil {
		h.log.Error("Delete the damaged database audit error:", err)
	}
	h.getRepair(w, r)
}

// fillEmptied brings the tables a repair emptied back from an archive, and
// nothing else. ok is false when it answered the request.
func (h *handlers) fillEmptied(w http.ResponseWriter, r *http.Request, archive []byte) (res backup.FillResult, ok bool) {
	res, err := h.backups.FillEmptied(r.Context(), archive)
	switch {
	case errors.Is(err, backup.ErrNothingEmptied):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "backups_page.fill_nothing", nil), "nothing_emptied")
		return res, false
	case errors.Is(err, backup.ErrOtherServer):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "backups_page.fill_other_server", nil), "other_server")
		return res, false
	case errors.Is(err, backup.ErrMadeAfterRepair):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "backups_page.fill_too_new", nil), "made_after_repair")
		return res, false
	case err != nil:
		kit.Fail(w, r, http.StatusBadRequest, errText(err))
		return res, false
	}
	details := "Only the tables a repair emptied"
	for _, t := range res.Tables {
		details += " | " + t.Table + ": " + strconv.Itoa(t.Added) + " rows back, " + strconv.Itoa(t.Kept) + " left out"
	}
	h.d.Note(r, h.log, "backup_restored", details)
	return res, true
}

type filledView struct {
	backup.FilledTable
	Label string `json:"label,omitempty"`
}

// filledTables are the tables of a fill, by name and with their counts.
func filledTables(r *http.Request, res backup.FillResult) (names []string, views []filledView) {
	names, views = []string{}, []filledView{}
	for _, t := range res.Tables {
		names = append(names, t.Table)
		views = append(views, filledView{FilledTable: t, Label: TableLabel(r, t.Table)})
	}
	return names, views
}

// filledList is views for the answer of a restore with other parts.
func filledList(views []filledView) []any {
	out := make([]any, len(views))
	for i, t := range views {
		o := branding.NewObject()
		o.Set("table", t.Table)
		if t.Label != "" {
			o.Set("label", t.Label)
		}
		o.Set("added_count", float64(t.Added))
		o.Set("kept_count", float64(t.Kept))
		out[i] = o
	}
	return out
}

type filledAnswer struct {
	Type            string       `json:"type"`
	Restored        []string     `json:"restored"`
	Skipped         []string     `json:"skipped"`
	Warnings        []string     `json:"warnings"`
	RequiresRestart bool         `json:"requires_restart"`
	SignedOut       bool         `json:"signed_out"`
	Filled          []filledView `json:"filled"`
}

// confirmed asks for the password or the second factor of the account.
func (h *handlers) confirmed(w http.ResponseWriter, r *http.Request) bool {
	refuse := func() bool {
		kit.FailCode(w, r, http.StatusUnauthorized, kit.T(r, "errors.no_permission", nil), "unauthorized")
		return false
	}
	user := kit.User(r)
	if h.d.Authn == nil || user == nil {
		return refuse()
	}
	acct, err := h.d.Authn.UserByID(r.Context(), user.ID)
	if err != nil || acct == nil {
		return refuse()
	}
	ok, err := stepup.Reconfirmed(w, r, h.d.Authn, acct)
	if err != nil {
		h.log.Error("Database repair step-up error:", err)
		h.serverError(w, r)
	}
	return ok && err == nil
}

func freeSpace(dir string) (int64, error) {
	free, _, _, err := updater.StatFree(dir)
	return free, err
}

// NoteRepair writes the audit entry of the repair the start carried out:
// who asked for it and what became of which tables. It goes into the log the
// repair left, so also when the repair had to empty the log.
func NoteRepair(ctx context.Context, d *kit.Deps, backups *backup.Service) error {
	path := backups.DatabaseFile()
	if path == "" {
		return nil
	}
	state, err := backup.ReadRepairState(path)
	if err != nil || state == nil || state.Audited {
		return err
	}
	details := "Emptied: " + orNone(state.Emptied) + " | Rebuilt without a loss: " + orNone(state.Rebuilt) + " | Damaged file kept as " + state.Kept
	if state.Error != "" {
		details = "Nothing was changed: " + state.Error + " | Asked for: " + orNone(state.Tables)
	}
	if state.By != "" {
		details += " | By: " + state.By
	}
	if err := d.Audit.Write(ctx, state.UserID, "database_repaired", details, state.IP); err != nil {
		return err
	}
	state.Audited = true
	return backup.SaveRepairState(path, *state)
}

func orNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}
