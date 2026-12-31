// Package ticketsync implements two-way synchronization between NeoDesk
// tickets and external ticket systems (starting with Zammad).
//
// # Connector interface
//
// Each external system implements Connector (connector.go) and registers
// itself at start with RegisterConnector. The core service manages the
// connection records, sealed credentials, outgoing event delivery (as a
// Sink of package integrations), scheduled polling, incoming webhooks,
// field mapping, link tracking and the activity log.
//
// # Two-way flow
//
// Outgoing changes arrive through the integrations event queue (sink
// "ticketsync") for ticket.created, ticket.changed, ticket.commented and
// ticket.closed, so retries, backoff and the delivery log come from
// package integrations. Incoming changes arrive either through a
// connection's signed public webhook route or through periodic polling
// (one cluster instance holds kit.LeaseTicketSync).
//
// # Three-layer loop guard
//
//  1. Origin tag: every local write made by sync carries origin
//     "sync:<connection id>". Sink.Targets never sends an event back to
//     the connection that produced it.
//  2. ID ledger: ticketsync_comments and ticketsync_attachments map local
//     IDs to remote IDs in both directions. An article or file already
//     recorded for the connection is dropped before writing.
//  3. Last remote state: ticketsync_links records the last mapped state,
//     priority, owner and title observed or written on the remote side.
//     Echoed updates whose mapped values match what is already stored are
//     dropped without calling back out.
//
// Per-(connection, ticket) and per-(connection, remote ticket) mutexes
// serialize outbound delivery and inbound webhook handling so a webhook
// triggered by an outgoing write waits until the link and ID ledger rows
// are committed.
//
// # What comes in
//
// A public comment an agent wrote in the external system goes on to the
// person who asked, by mail or to the computer, while the ticket is open
// (NewLocalComment.ForRequester). One the external system mailed to them is not
// mailed again (NewLocalComment.Mailed). A mail that came in there under an agent's
// address doesn't.
// Comments of others are for the console only. Texts are cut to a mail's
// length, and a connection takes in so many tickets and bytes of files an
// hour (PerHour); the rest waits for a later poll. A change older than the
// stored state (Link.RemoteUpdatedAt) brings only its new comments. With
// "import new tickets" on, tickets of the target group are imported,
// except those with the tag NeoDesk sets on its own.
//
// An imported ticket has no device: who reads it follows the setting for
// tickets without a device (access.TicketReach). So only a connection for
// all devices imports, and only tickets made after that was switched on.
//
// # What failed and what is under way
//
// A poll reads the tickets changed since its cursor, page by page, and the
// cursor only moves past what was read. A ticket that couldn't be taken over
// whole is read again (ticketsync_pending, kind "fetch"). What is sent is
// noted before the request, so an attempt whose answer got lost, or another
// instance, finds the article that is there instead of writing a second one
// (pending.go).
//
// A ticket deleted here keeps its link as a marker and isn't imported again.
// One deleted there is marked on the link and gets no more pushes.
//
// # Secrets and outgoing addresses
//
// API tokens and webhook signing secrets are sealed with the integrations
// Box ("ticketsync", connection ID, field name) and returned masked as
// integrations.Mask. Changing a connection's URL origin or disabling TLS
// certificate verification requires re-entering the API token. All
// outgoing requests go through integrations.Guard (no proxies, no
// loopback, link-local, multicast, unspecified or metadata addresses;
// private LAN addresses are allowed).
//
// # Tables
//
//   - ticketsync_connections: external system settings, mapping, sealed
//     secrets, health and poll timestamps.
//   - ticketsync_links: links between NeoDesk tickets and remote tickets,
//     plus last synced remote state.
//   - ticketsync_comments: bidirectional comment/article ID ledger.
//   - ticketsync_attachments: bidirectional attachment ID ledger.
//   - ticketsync_log: 30-day activity log for incoming, outgoing and
//     skipped sync actions.
package ticketsync
