package users

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/admintoken"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
	fieldroutes "github.com/neodeskapp/neodesk/neodesk-server/console/routes/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/stepup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Export and erasure of one account's personal data (user.personal_data):
//
//	GET  /api/users/{id}/personal-data         what the export and the erasure ask for, what the erasure
//	                                            removes, and the recordings under legal hold that stop it
//	POST /api/users/{id}/personal-data/export  {password?, code?}: the ZIP (personalexport.go)
//	POST /api/users/{id}/erase                 {password?, code?, recordings: "delete" or "keep"}
//	                                            (personalerase.go); 409 with the held recordings
//
// Both actions need the caller to prove again to be themselves
// (console/stepup), as Sign in as does: the password of a local account
// and the two-factor code when two-factor sign-in is on. An API token or
// another sign-in without a browser session can't, so both refuse them.
// Both write an audit entry; the erasure's names the account by its ID
// only.
//
// The erasure refuses the caller's own account, an account the caller
// may not change and the last Super admin that can sign in. An account
// of a directory or SCIM can be erased, but the directory makes it again
// at its next sign-in or sync unless it is removed there too.

// recordingChoice is what the erasure does with the recordings of the
// sessions the person ran.
const (
	recordingsDelete = "delete"
	recordingsKeep   = "keep"
)

// pdRefusal is why an export or an erasure is refused: the API's code,
// the language key of the text and the English text when the language
// files have none.
type pdRefusal struct {
	status  int
	code    string
	key     string
	english string
}

func (f *pdRefusal) text(r *http.Request) string {
	if t := kit.T(r, f.key, nil); t != f.key {
		return t
	}
	return f.english
}

var (
	pdToken = &pdRefusal{http.StatusForbidden, "personal_data_token", "personal_data.refused_token",
		"Exporting or erasing personal data needs a person in the console who confirms with their password. API tokens and the command line can't do it; use the console in a browser."}
	pdImpersonating = &pdRefusal{http.StatusForbidden, "personal_data_impersonating", "personal_data.refused_impersonating",
		"You are viewing NeoDesk as another account. Stop that first."}
	pdNeedsTwoFactor = &pdRefusal{http.StatusForbidden, "personal_data_needs_two_factor", "personal_data.refused_needs_two_factor",
		"Your account signs in through a directory or single sign-on, so the console can't check your password. Turn on two-factor sign-in to export or erase personal data."}
	pdSelf = &pdRefusal{http.StatusBadRequest, "personal_data_self", "personal_data.refused_self",
		"You can't erase your own account."}
	pdLastAdmin = &pdRefusal{http.StatusBadRequest, "personal_data_last_admin", "personal_data.refused_last_admin",
		"This is the last Super admin that can sign in. Give another account the Super admin role first."}
	pdRoleAbove = &pdRefusal{http.StatusForbidden, "personal_data_role_above_own", "personal_data.refused_role_above_own",
		"This account has more rights than yours."}
	pdHeld = &pdRefusal{http.StatusConflict, "personal_data_held", "personal_data.refused_held",
		"Recordings of this account's sessions are under legal hold. Lift the hold or wait until it ends, then erase the account."}
	pdChoice = &pdRefusal{http.StatusBadRequest, "personal_data_recordings_choice", "personal_data.recordings_choice_required",
		"Choose whether the recordings of the account's sessions are deleted or kept without the name."}
)

// pdFailure is the answer of a refusal.
type pdFailure struct {
	Success bool            `json:"success"`
	Error   string          `json:"error"`
	Code    string          `json:"code,omitempty"`
	Held    []heldRecording `json:"held,omitempty"`
}

func (h *handlers) refusePD(w http.ResponseWriter, r *http.Request, why *pdRefusal) {
	answer(w, r, why.status, pdFailure{Error: why.text(r), Code: why.code})
}

// byToken reports whether an API token (or anything else that is no
// browser session) signed the request in.
func byToken(r *http.Request) bool {
	if admintoken.FromRequest(r) != nil {
		return true
	}
	s := kit.Session(r)
	return s == nil || s.Ephemeral()
}

// heldRecording is a recording under legal hold, as the console lists it.
type heldRecording struct {
	ID         string          `json:"id"`
	DeviceID   string          `json:"device_id"`
	DeviceName string          `json:"device_name"`
	StartedMS  httpx.MilliTime `json:"started_at"`
	Reason     string          `json:"reason"`
	By         string          `json:"by"`
}

// heldOf are the recordings of the list that are under legal hold
// (recordings.Service.Held), the oldest first.
func (h *handlers) heldOf(ctx context.Context, list []*recordings.Recording) ([]heldRecording, error) {
	out := []heldRecording{}
	if len(list) == 0 || h.d.Recordings == nil {
		return out, nil
	}
	ids := make([]string, len(list))
	for i, r := range list {
		ids[i] = r.ID
	}
	held, err := h.d.Recordings.Held(ctx, ids)
	if err != nil {
		return nil, err
	}
	sort.Slice(held, func(i, j int) bool {
		if held[i].StartedMS != held[j].StartedMS {
			return held[i].StartedMS < held[j].StartedMS
		}
		return held[i].ID < held[j].ID
	})
	return listHeld(held), nil
}

// listHeld is held recordings as the console lists them, in their order.
func listHeld(held []*recordings.Recording) []heldRecording {
	out := []heldRecording{}
	for _, r := range held {
		out = append(out, heldRecording{ID: r.ID, DeviceID: r.DeviceID, DeviceName: r.DeviceName, StartedMS: r.StartedMS,
			Reason: r.HoldReason, By: r.HoldBy})
	}
	return out
}

// pdTarget is the account of the path and the caller's, with the
// refusals that apply to both actions.
type pdTarget struct {
	user   *account
	caller *authn.Account
	person person
	needs  stepup.Needs
}

// pdLoad loads the account of the path and the caller, and answers when
// either is missing. done reports that it answered.
func (h *handlers) pdLoad(w http.ResponseWriter, r *http.Request) (*pdTarget, bool) {
	userID, ok := pathID(r)
	if !ok {
		invalidID(w, r)
		return nil, true
	}
	ctx := r.Context()
	user, err := accountByID(ctx, h.d.Store, userID)
	if err != nil {
		h.serverError(w, r, "Personal data error:", err)
		return nil, true
	}
	if user == nil {
		failKey(w, r, http.StatusNotFound, "users.not_found")
		return nil, true
	}
	t := &pdTarget{user: user, person: h.personOf(ctx, user)}
	if id := kit.UserID(r); id != 0 {
		if t.caller, err = h.d.Authn.UserByID(ctx, id); err != nil {
			h.serverError(w, r, "Personal data error:", err)
			return nil, true
		}
	}
	if t.caller != nil {
		if t.needs, err = stepup.NeedsOf(ctx, h.d.Authn, t.caller); err != nil {
			h.serverError(w, r, "Personal data error:", err)
			return nil, true
		}
	}
	return t, false
}

// mayExport is why the caller may not export the account's data, nil
// when it may.
func (h *handlers) mayExport(r *http.Request, t *pdTarget) (*pdRefusal, error) {
	if byToken(r) || t.caller == nil {
		return pdToken, nil
	}
	if kit.Impersonation(r) != nil {
		return pdImpersonating, nil
	}
	if ok, err := h.mayChange(r, t.user); err != nil || !ok {
		return pdRoleAbove, err
	}
	if !t.needs.Password && !t.needs.Code {
		return pdNeedsTwoFactor, nil
	}
	return nil, nil
}

// mayErase is mayExport and the refusals of the erasure.
func (h *handlers) mayErase(r *http.Request, t *pdTarget) (*pdRefusal, error) {
	if why, err := h.mayExport(r, t); why != nil || err != nil {
		return why, err
	}
	if isSessionAccount(r, t.user.ID.V) {
		return pdSelf, nil
	}
	last, err := isLastSuperAdmin(r.Context(), h.d.Store, t.user.ID.V, t.user.role(), h.now())
	if err != nil {
		return nil, err
	}
	if last {
		return pdLastAdmin, nil
	}
	return nil, nil
}

// pdAllowed is whether an action may go on, and why not.
type pdAllowed struct {
	Allowed bool   `json:"allowed"`
	Code    string `json:"code,omitempty"`
	Error   string `json:"error,omitempty"`
}

func allowedOf(r *http.Request, why *pdRefusal) pdAllowed {
	if why == nil {
		return pdAllowed{Allowed: true}
	}
	return pdAllowed{Code: why.code, Error: why.text(r)}
}

// erasureCounts are what an erasure would change, as counts.
type erasureCounts struct {
	AuditEntries   int64 `json:"audit_entries"`
	Tickets        int64 `json:"tickets"`
	TicketComments int64 `json:"ticket_comments"`
	ChatMessages   int64 `json:"chat_messages"`
	DirectChats    int64 `json:"direct_conversations"`
	Sessions       int64 `json:"sessions"`
	ConnectionLogs int64 `json:"connection_sessions"`
	APITokens      int64 `json:"api_tokens"`
	Passkeys       int64 `json:"passkeys"`
	ClientSignIns  int64 `json:"client_sign_ins"`
	OtherRecords   int64 `json:"other_records"`
	Recordings     int64 `json:"recordings"`
}

func (h *handlers) erasureCounts(ctx context.Context, p person, recs int) (erasureCounts, error) {
	c := newColumns(h.d.Store)
	out := erasureCounts{Recordings: int64(recs)}
	id := strconv.FormatInt(p.ID, 10)
	where, args := wroteMessage(ctx, c, p)
	queries := []struct {
		into         *int64
		table, where string
		need         []string
		args         []any
	}{
		{&out.AuditEntries, "audit_log", `user_id = ? OR target_user_id = ?`, []string{"user_id", "target_user_id"}, []any{p.ID, p.ID}},
		{&out.Tickets, "tickets", `created_by = ? OR assigned_to = ?`, []string{"created_by", "assigned_to"}, []any{p.Username, p.Username}},
		{&out.TicketComments, "ticket_comments", `author = ?`, []string{"author"}, []any{p.Username}},
		{&out.ChatMessages, "chat_messages", where, []string{"from_id"}, args},
		{&out.DirectChats, "chat_conversations", `id LIKE ? OR id LIKE ?`, []string{"id"}, []any{"dm:" + id + ":%", "dm:%:" + id}},
		{&out.Sessions, "panel_sessions", `user_id = ?`, []string{"user_id"}, []any{p.ID}},
		{&out.ConnectionLogs, "peer_connection_sessions", `username = ?`, []string{"username"}, []any{p.Username}},
		{&out.APITokens, "admin_tokens", `user_id = ?`, []string{"user_id"}, []any{p.ID}},
		{&out.Passkeys, "passkey_credentials", `user_id = ?`, []string{"user_id"}, []any{p.ID}},
		{&out.ClientSignIns, "access_tokens", `user_id = ?`, []string{"user_id"}, []any{p.ID}},
	}
	for _, q := range queries {
		n, err := c.count(ctx, q.table, q.where, q.need, q.args...)
		if err != nil {
			return out, err
		}
		*q.into = n
	}
	for _, ref := range allNameRefs() {
		n, err := c.count(ctx, ref.table, ref.column+` = ?`, []string{ref.column}, ref.value(p.Username))
		if err != nil {
			return out, err
		}
		out.OtherRecords += n
	}
	// Device field values it set, which stay set by no one
	n, err := c.count(ctx, "device_field_values", `updated_by_id = ?`, []string{"updated_by_id"}, p.ID)
	if err != nil {
		return out, err
	}
	out.OtherRecords += n
	return out, nil
}

// pdCheck is the answer of GET /api/users/{id}/personal-data.
type pdCheck struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	// Needs is what both actions ask of the caller.
	Needs  stepup.Needs `json:"needs"`
	Export pdAllowed    `json:"export"`
	Erase  pdAllowed    `json:"erase"`
	// Provider is the directory or single sign-on the account comes
	// from, "" for a local account: it makes the account again unless it
	// is removed there too.
	Provider string        `json:"provider"`
	Counts   erasureCounts `json:"counts"`
	// Held are the recordings under legal hold that stop the erasure.
	Held []heldRecording `json:"held"`
}

// personalData answers GET /api/users/{id}/personal-data.
func (h *handlers) personalData(w http.ResponseWriter, r *http.Request) {
	t, done := h.pdLoad(w, r)
	if done {
		return
	}
	ctx := r.Context()
	exportWhy, err := h.mayExport(r, t)
	if err != nil {
		h.serverError(w, r, "Personal data error:", err)
		return
	}
	eraseWhy, err := h.mayErase(r, t)
	if err != nil {
		h.serverError(w, r, "Personal data error:", err)
		return
	}
	recs, held, err := h.recordingsOf(ctx, t.person.ID)
	if err != nil {
		h.serverError(w, r, "Personal data error:", err)
		return
	}
	if eraseWhy == nil && len(held) > 0 {
		eraseWhy = pdHeld
	}
	counts, err := h.erasureCounts(ctx, t.person, len(recs))
	if err != nil {
		h.serverError(w, r, "Personal data error:", err)
		return
	}
	provider := t.person.Provider
	if provider == "local" {
		provider = ""
	}
	answer(w, r, http.StatusOK, struct {
		Success bool    `json:"success"`
		Data    pdCheck `json:"data"`
	}{true, pdCheck{ID: t.person.ID, Username: t.person.Username, Needs: t.needs, Export: allowedOf(r, exportWhy),
		Erase: allowedOf(r, eraseWhy), Provider: provider, Counts: counts, Held: held}})
}

// recordingsOf are the recordings of the sessions the account ran, and
// those of them under legal hold.
func (h *handlers) recordingsOf(ctx context.Context, id int64) ([]*recordings.Recording, []heldRecording, error) {
	if h.d.Recordings == nil {
		return nil, []heldRecording{}, nil
	}
	list, err := h.d.Recordings.OfAccount(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	held, err := h.heldOf(ctx, list)
	return list, held, err
}

// proven checks the caller's password and code (console/stepup) and
// answers when they don't fit.
func (h *handlers) proven(w http.ResponseWriter, r *http.Request, caller *authn.Account, password, code string) bool {
	res, err := stepup.Check(r.Context(), h.d.Authn, caller, kit.ClientIP(r), password, strings.TrimSpace(code))
	if err != nil {
		h.serverError(w, r, "Personal data error:", err)
		return false
	}
	var why *pdRefusal
	switch res.Reason {
	case "":
		return true
	case stepup.PasswordRequired:
		why = &pdRefusal{http.StatusBadRequest, "personal_data_password_required", "personal_data.password_required", "Enter your password."}
	case stepup.CodeRequired:
		why = &pdRefusal{http.StatusBadRequest, "personal_data_code_required", "personal_data.code_required", "Enter the code from your authenticator app."}
	case stepup.WrongPassword:
		// 400, not 401: the caller is still signed in
		why = &pdRefusal{http.StatusBadRequest, "personal_data_wrong_password", "personal_data.wrong_password", "That is not your password."}
	case stepup.WrongCode:
		why = &pdRefusal{http.StatusBadRequest, "personal_data_wrong_code", "personal_data.wrong_code", "That code is not right. Enter the current code from your authenticator app."}
	case stepup.Locked:
		w.Header().Set("Retry-After", strconv.FormatInt(res.RetryAfter, 10))
		answer(w, r, http.StatusTooManyRequests, pdFailure{Error: kit.T(r, "auth.too_many_attempts", nil), Code: "account_locked"})
		return false
	case stepup.TooManyCodes:
		stepup.Refuse(w, r, h.d.Authn, caller, res)
		return false
	default:
		why = &pdRefusal{http.StatusBadRequest, res.Reason, "", res.Reason}
	}
	h.refusePD(w, r, why)
	return false
}

// pdBody is the body of both actions.
type pdBody struct {
	Password   string `json:"password"`
	Code       string `json:"code"`
	Recordings string `json:"recordings"`
}

func readPDBody(r *http.Request) pdBody {
	body := kit.Body(r)
	var b pdBody
	b.Password, _ = body.Get("password").Str()
	b.Code, _ = body.Get("code").Str()
	b.Recordings, _ = body.Get("recordings").Str()
	return b
}

// exportPersonalData answers POST /api/users/{id}/personal-data/export
// with the ZIP. The audit entry is written before the answer, and no
// answer goes out when it can't be written.
func (h *handlers) exportPersonalData(w http.ResponseWriter, r *http.Request) {
	if byToken(r) {
		h.refusePD(w, r, pdToken)
		return
	}
	t, done := h.pdLoad(w, r)
	if done {
		return
	}
	why, err := h.mayExport(r, t)
	if err != nil {
		h.serverError(w, r, "Personal data export error:", err)
		return
	}
	if why != nil {
		h.refusePD(w, r, why)
		return
	}
	body := readPDBody(r)
	if !h.proven(w, r, t.caller, body.Password, body.Code) {
		return
	}
	zipped, err := h.buildExport(r.Context(), t.person, fieldroutes.ViewerOf(h.d, r), kit.ActorID(r), h.now())
	if err != nil {
		h.serverError(w, r, "Personal data export error:", err)
		return
	}
	if err := h.d.LogAccountAction(r, t.person.ID, "personal_data_exported",
		fmt.Sprintf("Exported the personal data of account %d", t.person.ID)); err != nil {
		h.serverError(w, r, "Personal data export error:", err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="neodesk-personal-data-%d.zip"`, t.person.ID))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(zipped)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(zipped)
}

// beforeErase, when a test sets it, runs after the checks of an erasure
// and before the erasure itself.
var beforeErase func(*http.Request)

// erase answers POST /api/users/{id}/erase.
func (h *handlers) erase(w http.ResponseWriter, r *http.Request) {
	if byToken(r) {
		h.refusePD(w, r, pdToken)
		return
	}
	t, done := h.pdLoad(w, r)
	if done {
		return
	}
	why, err := h.mayErase(r, t)
	if err != nil {
		h.serverError(w, r, "Erase account error:", err)
		return
	}
	if why != nil {
		h.refusePD(w, r, why)
		return
	}
	body := readPDBody(r)
	choice := strings.TrimSpace(body.Recordings)
	if choice != recordingsDelete && choice != recordingsKeep {
		h.refusePD(w, r, pdChoice)
		return
	}
	ctx := r.Context()
	_, held, err := h.recordingsOf(ctx, t.person.ID)
	if err != nil {
		h.serverError(w, r, "Erase account error:", err)
		return
	}
	if len(held) > 0 {
		answer(w, r, pdHeld.status, pdFailure{Error: pdHeld.text(r), Code: pdHeld.code, Held: held})
		return
	}
	if !h.proven(w, r, t.caller, body.Password, body.Code) {
		return
	}
	if beforeErase != nil {
		beforeErase(r)
	}
	out, err := h.eraseChecked(r, t, choice)
	var heldErr *recordings.HeldError
	if errors.As(err, &heldErr) {
		// A hold came after the check above
		answer(w, r, pdHeld.status, pdFailure{Error: pdHeld.text(r), Code: pdHeld.code, Held: listHeld(heldErr.Held)})
		return
	}
	if err != nil {
		h.serverError(w, r, "Erase account error:", err)
		return
	}
	answer(w, r, http.StatusOK, struct {
		Success bool   `json:"success"`
		Data    erased `json:"data"`
	}{true, out})
}

// eraseChecked erases an account the checks let go: the recordings go or
// lose the name as chosen, its running sessions end, what a delete takes
// goes, the records that stay lose the person (anonymise), and one audit
// entry names who erased and the account's ID.
//
// The recordings come first, in one step with a second hold check
// (recordings.Service.EraseAccount): a hold set since the check of the
// route stops the erasure with *recordings.HeldError before anything
// changed.
func (h *handlers) eraseChecked(r *http.Request, t *pdTarget, choice string) (erased, error) {
	ctx := r.Context()
	p := t.person
	var deleted, kept int64
	if h.d.Recordings != nil {
		n, err := h.d.Recordings.EraseAccount(ctx, p.ID, choice == recordingsDelete)
		if err != nil {
			return erased{}, err
		}
		if choice == recordingsDelete {
			deleted = n
		} else {
			kept = n
		}
	}
	if err := h.endSessions(r, p.ID, false); err != nil {
		return erased{}, err
	}
	// Revokes the API tokens and ends what they made, removes the
	// organization memberships and unassigns the open tickets
	if err := h.leftovers(r, t.user); err != nil {
		return erased{}, err
	}
	var out erased
	var files []string
	if err := h.d.Store.InTx(ctx, func(tx *store.Tx) error {
		var err error
		out, files, err = anonymise(ctx, tx, p)
		return err
	}); err != nil {
		return erased{}, err
	}
	out.RecordingsDeleted, out.RecordingsKept = deleted, kept
	if err := h.wipe(r, t.user); err != nil {
		return out, err
	}
	removeChatFiles(chatFilesDir(h.d), files)
	details := fmt.Sprintf("Erased account %d and its personal data; recordings of its sessions %s: %d", p.ID,
		map[string]string{recordingsDelete: "deleted", recordingsKeep: "kept without the name"}[choice], deleted+kept)
	return out, h.d.LogAccountAction(r, p.ID, "user_erased", details)
}

// chatFilesDir is the chat's folder of files (routes/chat FilesDir).
func chatFilesDir(d *kit.Deps) string {
	if d.Config == nil || d.Config.ConsoleDir == "" {
		return ""
	}
	return filepath.Join(d.Config.ConsoleDir, "data", "chat-files")
}
