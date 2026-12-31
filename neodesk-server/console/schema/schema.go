// Package schema brings a database to the schema a started console has.
//
// The store's Migrate creates the console's core tables. Its features
// (the audit chain, the sessions, chat, recordings, API tokens, passkeys,
// SCIM and the rest) add their own tables and columns when the console
// starts. Ensure runs all of those steps, so that the console's start and
// the move between SQLite and PostgreSQL (package migrate) create the same
// tables by the same code.
package schema

import (
	"context"
	"fmt"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail"

	"github.com/neodeskapp/neodesk/neodesk-server/console/admintoken"
	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/chatstore"
	"github.com/neodeskapp/neodesk/neodesk-server/console/detections"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations/channels"
	"github.com/neodeskapp/neodesk/neodesk-server/console/lifecycle"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mailintake"
	"github.com/neodeskapp/neodesk/neodesk-server/console/passkeys"
	"github.com/neodeskapp/neodesk/neodesk-server/console/passwordlinks"
	"github.com/neodeskapp/neodesk/neodesk-server/console/people"
	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/tickets"
	"github.com/neodeskapp/neodesk/neodesk-server/console/scim"
	"github.com/neodeskapp/neodesk/neodesk-server/console/securityalerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

// step is one feature's part of the schema.
type step struct {
	name   string
	ensure func(context.Context, *store.DB) error
}

// steps are the features' schema steps in the order the console has always
// run them at its start.
var steps = []step{
	// every audit entry is sealed into a hash chain (auditlog/chain.go)
	{"audit chain", auditlog.Ensure},
	{"sessions", session.EnsureSchema},
	// the outgoing integrations and the notification channels
	{"integrations", integrations.Ensure},
	{"notification channels", channels.Ensure},
	// the chat's tables beside the messages the API server keeps (A242)
	{"chat", chatstore.Ensure},
	{"recordings", recordings.Ensure},
	// what the tickets of NeoDesk Companion add to the tickets tables (A277)
	{"tickets", tickets.Ensure},
	{"mail intake", mailintake.Ensure},
	// external ticket system synchronization (e.g. Zammad)
	{"ticket sync", ticketsync.Ensure},
	// the connections to Wazuh servers
	{"wazuh", wazuh.Ensure},
	{"password links", passwordlinks.Ensure},
	{"account tables", authn.EnsureAccountTables},
	{"passkeys", passkeys.Ensure},
	{"SCIM", scim.Ensure},
	{"account lifecycle", lifecycle.Ensure},
	{"time zones", people.Ensure},
	{"security alerts", securityalerts.Ensure},
	{"security detections", detections.Ensure},
	{"API tokens", admintoken.EnsureSchema},
	// the SMTP settings' members under their names since 4.0.0
	{"mail settings names", mail.EnsureNames},
}

// Ensure creates the tables and columns the console's features add at
// its start, on a database the store has migrated. Every step only adds
// what is missing, so it runs at every start.
func Ensure(ctx context.Context, db *store.DB) error {
	for _, s := range steps {
		if err := s.ensure(ctx, db); err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
	}
	return nil
}
