package api

import (
	"log"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// noteSignOn notes whether the identity provider sent a user name
// (db.NoteSignOnByAddress). The sign-on goes on when the note can't be
// written.
func (s *Server) noteSignOn(result *auth.OIDCResult) {
	if err := db.NoteSignOnByAddress(s.db, result.NameFromAddress); err != nil {
		log.Printf("[OIDC] Noting whether the provider sends user names: %v", err)
	}
}

// LogSignOnWaiting writes to the server log how many accounts need an email
// address before they can sign in with single sign-on, and nothing when none
// does. The console shows the same on its overview; the log is for a server
// without it and for one nobody can sign in to.
func (s *Server) LogSignOnWaiting() {
	waiting, err := db.SignOnWaiting(s.db)
	if err != nil {
		log.Printf("[OIDC] Reading which accounts need an email address: %v", err)
		return
	}
	if len(waiting) == 0 {
		return
	}
	need, they := "accounts need", "they"
	if len(waiting) == 1 {
		need, they = "account needs", "it"
	}
	log.Printf(`[OIDC] %d %s an email address before %s can sign in with single sign-on. `+
		`Enter it under People, or for all at once on the server: "neodesk-server signon-address --domain DOMAIN --dry-run" `+
		`lists the addresses, and without --dry-run it enters them`,
		len(waiting), need, they)
}
