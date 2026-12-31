// Package mailintake is tickets by mail: the server reads mailboxes over
// IMAP, a mail opens a ticket, a reply becomes a comment on its ticket,
// and the person who wrote in gets a mail when staff answer or the
// ticket's status changes.
//
// # Reading
//
// Service.Run polls every mailbox that is switched on once a minute, on
// the instance that holds the lease. A mailbox is a row of
// mailintake_mailboxes: host, port, TLS or STARTTLS, user name and the
// password sealed with the integrations' Box. The connection goes
// through the integrations' Guard. How far a folder was read is kept as
// its UIDVALIDITY and the last UID; the first poll only notes where the
// folder ends, so the mail that was there before opens no tickets.
//
// Each mail is claimed by its Message-ID in mailintake_messages before
// anything is made of it, so a mail read twice, or by two instances,
// opens one ticket. That table is also the log the console shows.
//
// # Which ticket
//
// A mail belongs to a ticket when it names a mail of that ticket in
// In-Reply-To or References (the mails read and the mails sent are both
// in mailintake_messages), or when its subject carries the ticket's
// number as "[#12]", it comes from the address the ticket is from and the
// ticket is open. The comment such a mail becomes begins with a line that
// says its sender was not checked. Anything else opens a ticket, also a mail with the verdict
// dmarc=fail of a mail server. A reply to a mail of a resolved or
// closed ticket opens it again.
//
// # What is left alone
//
// Automatic says why a mail is no person's: an automatic answer
// (Auto-Submitted, X-Autoreply and its kin, X-Auto-Response-Suppress),
// bulk and list mail (Precedence), a delivery report (an empty
// Return-Path, multipart/report, mailer-daemon and postmaster), or one of
// the server's own mails that came back. Such a mail opens no ticket,
// becomes no comment and is never answered. An address that sends more
// than MaxPerSenderHour mails in an hour is left alone for the rest of
// it, which ends a loop none of the checks caught.
//
// A mailbox takes in so many tickets and bytes within an hour (PerHour).
// The mails after that stay unread in the mailbox, its last error says so,
// and a later poll takes them.
//
// # Mails out
//
// Service.Sink is a sink of the integrations' queue: ticket.created from
// a mail gets the confirmation with the ticket's number (while the mailbox
// opened no more than PerHour.Confirmations within the hour), a public comment
// of staff and a change of status each get a mail. They go out through
// the console's mail service in the server's layout, with the ticket's
// number in the subject, the conversation's Message-IDs in In-Reply-To
// and References, the mailbox's address as Reply-To, and Auto-Submitted
// on the ones the server writes on its own. What a mail did itself (the
// person's reply, the reopening that came with it) is not mailed back.
package mailintake
