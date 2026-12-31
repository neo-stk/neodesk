package tickets

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/mailintake"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
)

// syncComment adds a public comment as the ticket sync does.
func syncComment(t *testing.T, h *handlers, ticket int64, author, body string, fromAgent, forRequester bool) {
	t.Helper()
	if _, err := (&Sync{h: h}).AddComment(context.Background(), ticketsync.NewLocalComment{
		TicketID: ticket, Author: author, Body: body, FromAgent: fromAgent, ForRequester: forRequester, Origin: ticketsync.Origin("tsy_1"),
	}); err != nil {
		t.Fatal(err)
	}
}

// mailedComment is syncComment for an agent's reply the external system mailed.
func mailedComment(t *testing.T, h *handlers, ticket int64, body string) {
	t.Helper()
	if _, err := (&Sync{h: h}).AddComment(context.Background(), ticketsync.NewLocalComment{
		TicketID: ticket, Author: "Kim", Body: body, FromAgent: true, ForRequester: true, Mailed: true, Origin: ticketsync.Origin("tsy_1"),
	}); err != nil {
		t.Fatal(err)
	}
}

// An agent's reply from the external ticket system is mailed under the
// name that system gave. One that system mailed itself and everybody else's
// comment are not mailed. The console shows them all.
func TestASyncedAgentReplyIsMailed(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		d, _ := opened(t, db)
		if _, err := db.Exec(context.Background(), `INSERT INTO users (id, username, password_hash, role, first_name, last_name)
			VALUES (6, 'mara', 'x', 'operator', 'Mara', 'Jensen')`); err != nil {
			t.Fatal(err)
		}
		id := d.tickets()[0].ID
		syncComment(t, d.h, id, "mara", "Try the second tray", true, true)
		syncComment(t, d.h, id, "mara", "Me too", false, false)
		syncComment(t, d.h, id, "mara", "Written after the end", true, false)
		mailedComment(t, d.h, id, "Sent by mail")
		d.deliver()
		sent := d.out.take()
		if len(sent) != 1 || sent[0].Mail.Quote != "Try the second tray" || sent[0].Mail.Heading != "mara answered your ticket" {
			t.Fatalf("mails %+v", sent)
		}
		comments := d.tickets()[0].Comments
		if len(comments) != 4 {
			t.Fatalf("the console shows %+v", comments)
		}
		for _, c := range comments {
			if c.From != "sync" {
				t.Errorf("comment %+v", c)
			}
		}
	})
}

// The computer a ticket came from is told of an agent's reply, and its app
// lists and counts the agents' public comments only.
func TestASyncedAgentReplyReachesTheComputer(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		g := newDeviceGroup(t, db)
		ticket := g.openTicket()
		id, _ := strconv.ParseInt(ticket, 10, 64)

		syncComment(t, g.h, id, "Somebody", "Me too", false, false)
		if frames := g.sent(); len(frames) != 0 {
			t.Errorf("frames for a comment no agent wrote: %+v", frames)
		}
		// an author's name is shown as it came, also when an account has it
		syncComment(t, g.h, id, testUsers["operator"].Username, "Try the second tray", true, true)
		if frames := g.sent(); len(frames) != 1 || frames[0].device != deviceA || frames[0].typ != "ticket.updated" {
			t.Errorf("frames for an agent's reply: %+v", frames)
		}
		detail := decode(t, g.device(tokenA, "GET", "/api/tickets/nd/"+ticket, ""))
		comments := detail["comments"].([]any)
		if len(comments) != 1 || comments[0].(map[string]any)["body"] != "Try the second tray" ||
			comments[0].(map[string]any)["author_name"] != testUsers["operator"].Username {
			t.Errorf("comments on the computer: %+v", comments)
		}
		if replies := detail["ticket"].(map[string]any)["replies"]; replies != float64(1) {
			t.Errorf("replies on the computer: %v", replies)
		}
		mailedComment(t, g.h, id, "Sent by mail")
		if frames := g.sent(); len(frames) != 1 || frames[0].typ != "ticket.updated" {
			t.Errorf("frames for a reply that was mailed: %+v", frames)
		}
		detail = decode(t, g.device(tokenA, "GET", "/api/tickets/nd/"+ticket, ""))
		if comments := detail["comments"].([]any); len(comments) != 2 {
			t.Errorf("comments on the computer after a mailed reply: %+v", comments)
		}
	})
}

// A synced ticket's description and comments are as long as a mail's text
// at most.
func TestSyncedTextsAreCut(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		d, _ := opened(t, db)
		long := strings.Repeat("ä", mailintake.MaxText+500)
		id, err := (&Sync{h: d.h}).Open(context.Background(), ticketsync.NewLocalTicket{Title: "Long", Description: long, Origin: ticketsync.Origin("tsy_1")})
		if err != nil {
			t.Fatal(err)
		}
		syncComment(t, d.h, id, "Kim", long, true, true)
		for _, ticket := range d.tickets() {
			if ticket.ID != id {
				continue
			}
			want := strings.Repeat("ä", mailintake.MaxText) + "\n[…]"
			if ticket.Description != want || len(ticket.Comments) != 1 || ticket.Comments[0].Body != want {
				t.Errorf("description of %d bytes, comments %d", len(ticket.Description), len(ticket.Comments))
			}
			return
		}
		t.Error("the ticket is missing")
	})
}
