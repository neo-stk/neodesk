package users

import (
	"cmp"
	"context"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/brandmail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/passwordlinks"
	"github.com/neodeskapp/neodesk/neodesk-server/console/people"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/emailchange"
	"github.com/neodeskapp/neodesk/neodesk-server/console/securitymail"
)

// Inviting by mail: an account made with POST /api/users/invite gets no
// password. Its email address gets a link where the person chooses one
// (passwordlinks); until then nobody can sign in to it.

// mailReady reports whether the console has SMTP settings to send with.
func (h *handlers) mailReady(ctx context.Context) bool {
	return h.d.Mail.Ready(ctx)
}

// consoleBase is the address people reach the console at: the configured
// public address, else the address of the request.
func (h *handlers) consoleBase(r *http.Request) string {
	if h.d.Mail != nil {
		if base := h.d.Mail.GetPanelBaseURL(); base != "" {
			return base
		}
	}
	return kit.Origin(r)
}

// sendLink makes a new link of the purpose for the account, which ends
// its earlier one, and mails it to the address in the language given, or
// for "" in the recipient's language: the account's preferred language,
// else the console's default (not the admin's who sends it). It reports
// whether the mail server took the mail, and until when the link works.
func (h *handlers) sendLink(r *http.Request, userID int64, username, to, purpose, language string) (bool, time.Time, error) {
	ctx := r.Context()
	token, expires, err := h.links.Issue(ctx, userID, purpose, kit.UserName(r))
	if err != nil {
		return false, time.Time{}, err
	}
	base := strings.TrimRight(h.consoleBase(r), "/")
	t, lang, zone := securitymail.ReaderOf(ctx, h.d, userID)
	if language != "" {
		t, lang = securitymail.Translator(h.d, language), language
	}
	brand := brandmail.Of(h.d.Branding)
	brand.Host = brandmail.HostOf(base)
	m := passwordlinks.BuildMail(t, passwordlinks.MailFacts{
		Purpose: purpose, Lang: lang, Link: passwordlinks.SetPasswordLink(base, token), Username: username,
		Sender: emailchange.SenderName(r, h.d), SenderEmail: people.EmailOf(r.Context(), h.d.Store, kit.UserID(r)), Expires: expires, Reader: zone, Branding: brand,
	})
	m.Host = brand.Host
	sent, err := h.d.Mail.SendEmail(ctx, mail.Email{To: []string{to}, Mail: m})
	if err != nil || !sent {
		return false, expires, err
	}
	return true, expires, nil
}

// usernameChars are the characters a username may have.
var usernameChars = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// usernameFromEmail is the username of an invited account that was given
// none: the part of the address before the @, with what a username may not
// hold left out, and a number after it while the name is taken.
func (h *handlers) usernameFromEmail(r *http.Request, email string) (string, error) {
	local, _, _ := strings.Cut(email, "@")
	base := strings.Trim(usernameChars.ReplaceAllString(local, ""), ".-_")
	if len(base) > 60 {
		base = base[:60]
	}
	for len(base) < 3 {
		base += "_"
	}
	name := base
	for n := 2; ; n++ {
		taken, err := usernameTaken(r.Context(), h.d.Store, name)
		if err != nil || !taken {
			return name, err
		}
		if n > 999 {
			return "", sayKey(r, http.StatusBadRequest, "users.username_exists")
		}
		name = base + "-" + strconv.Itoa(n)
	}
}

// resendInvite answers POST /api/users/{id}/invite: a new invite link for
// an account that has not signed in yet, mailed to its address. The link
// before stops working.
func (h *handlers) resendInvite(w http.ResponseWriter, r *http.Request) {
	userID, ok := pathID(r)
	if !ok {
		invalidID(w, r)
		return
	}
	ctx := r.Context()
	user, err := accountByID(ctx, h.d.Store, userID)
	if err != nil {
		kit.ServerError(w, r, h.log, "Resend invite error:", err)
		return
	}
	if user == nil {
		failKey(w, r, http.StatusNotFound, "users.not_found")
		return
	}
	if ok, err := h.mayChange(r, user); err != nil {
		kit.ServerError(w, r, h.log, "Resend invite error:", err)
		return
	} else if !ok {
		sent(w, r, errRoleAboveOwn)
		return
	}
	email := addressOf(user)
	switch {
	case !isLocalAccount(user):
		failKey(w, r, http.StatusBadRequest, "users.link_local_only")
		return
	case email == "":
		failKey(w, r, http.StatusBadRequest, "users.invite_email_required")
		return
	case user.signedIn():
		failKey(w, r, http.StatusConflict, "users.invite_signed_in")
		return
	case !h.mailReady(ctx):
		failKey(w, r, http.StatusConflict, "users.invite_needs_email")
		return
	}
	delivered, _, err := h.sendLink(r, user.ID.V, user.username(), email, passwordlinks.PurposeInvite, "")
	if err != nil {
		kit.ServerError(w, r, h.log, "Resend invite error:", err)
		return
	}
	if !delivered {
		failKey(w, r, http.StatusBadGateway, "users.link_mail_failed")
		return
	}
	if err := h.d.LogAccountAction(r, user.ID.V, "user_invite_sent", "Sent an invite to user: "+user.username()); err != nil {
		kit.ServerError(w, r, h.log, "Resend invite error:", err)
		return
	}
	goapipath.WriteJSON(w, r, http.StatusOK, done{Success: true})
}

// isLocalAccount reports whether the account signs in with a password of
// this console.
func isLocalAccount(a *account) bool {
	v := a.AuthProvider.Value()
	return !v.Truthy() || (v.IsString() && v.Str() == "local")
}

// pendingInvite is an invite that was not used yet.
type pendingInvite struct {
	UserID    int64  `json:"user_id"`
	ExpiresAt string `json:"expires_at"`
	Expired   bool   `json:"expired"`
}

// invites answers GET /api/users/invites: the accounts whose invite was
// not used yet, with when it expires, and whether the console can send
// mail (mail_ready). Expired invites stay listed for 30 days.
func (h *handlers) invites(w http.ResponseWriter, r *http.Request) {
	pending, err := h.links.Invites(r.Context())
	if err != nil {
		kit.ServerError(w, r, h.log, "List invites error:", err)
		return
	}
	out := make([]pendingInvite, 0, len(pending))
	for id, inv := range pending {
		out = append(out, pendingInvite{UserID: id, ExpiresAt: httpx.ISOTime(inv.ExpiresAt), Expired: inv.Expired})
	}
	slices.SortFunc(out, func(a, b pendingInvite) int { return cmp.Compare(a.UserID, b.UserID) })
	goapipath.WriteJSON(w, r, http.StatusOK, struct {
		Success bool `json:"success"`
		Data    any  `json:"data"`
	}{true, map[string]any{"invites": out, "mail_ready": h.mailReady(r.Context())}})
}

// revokeInvite answers DELETE /api/users/{id}/invite: the invite of an
// account that never signed in is withdrawn. Its link stops working and
// the account is deleted: it never signed in, so it holds nothing of its
// own, only what the admin gave it. An account that has signed in, or has
// no invite (open or expired), is refused; it is deleted with Delete.
func (h *handlers) revokeInvite(w http.ResponseWriter, r *http.Request) {
	userID, ok := pathID(r)
	if !ok {
		invalidID(w, r)
		return
	}
	ctx := r.Context()
	user, err := accountByID(ctx, h.d.Store, userID)
	if err != nil {
		kit.ServerError(w, r, h.log, "Revoke invite error:", err)
		return
	}
	if user == nil {
		failKey(w, r, http.StatusNotFound, "users.not_found")
		return
	}
	if ok, err := h.mayChange(r, user); err != nil {
		kit.ServerError(w, r, h.log, "Revoke invite error:", err)
		return
	} else if !ok {
		sent(w, r, errRoleAboveOwn)
		return
	}
	pending, err := h.links.Invites(ctx)
	if err != nil {
		kit.ServerError(w, r, h.log, "Revoke invite error:", err)
		return
	}
	if _, invited := pending[user.ID.V]; !invited || user.signedIn() || isSessionAccount(r, user.ID.V) {
		failKey(w, r, http.StatusConflict, "users.invite_none")
		return
	}
	if last, err := isLastSuperAdmin(ctx, h.d.Store, user.ID.V, user.role(), h.now()); err != nil {
		kit.ServerError(w, r, h.log, "Revoke invite error:", err)
		return
	} else if last {
		failKey(w, r, http.StatusBadRequest, "users.last_super_admin")
		return
	}
	if err := h.wipe(r, user); err != nil {
		kit.ServerError(w, r, h.log, "Revoke invite error:", err)
		return
	}
	if err := h.d.LogAccountAction(r, user.ID.V, "user_invite_revoked", "Withdrew the invite of user "+user.username()+" and deleted the account, which never signed in"); err != nil {
		kit.ServerError(w, r, h.log, "Revoke invite error:", err)
		return
	}
	goapipath.WriteJSON(w, r, http.StatusOK, done{Success: true})
}
