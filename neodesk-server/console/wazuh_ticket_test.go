package console

import (
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/alerts"
	"github.com/neo-stk/neodesk/neodesk-server/console/i18n"
)

// The ticket a Wazuh alert opened on the first real server read "Wazuh
// raised rule 5710 (level 5) on agent ndlab-linux at
// 2026-12-07T15:59:50Z: …" in a German console. A ticket is one text for
// everyone, so it is written in the server's default language, with the
// time formatted in the server's zone and the device by name and id.
func TestWazuhTicketIsWrittenInTheServersLanguage(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ticket := alerts.WazuhTicket{RuleName: "Fernhill proof", Description: "English fallback", WazuhRule: "5710", Level: 5,
		Where: "ndlab-linux (523280558)", WazuhText: "sshd: Attempt to login using a non-existent user",
		TimeMS: time.Date(2026, 12, 7, 15, 59, 50, 0, time.UTC).UnixMilli()}
	b := i18n.New("static/files/lang", "de")
	b.Load()
	got := wazuhTicketText(b, ticket)
	for _, want := range []string{"Wazuh hat Regel 5710 (Stufe 5) auf ndlab-linux (523280558) am ", "sshd: Attempt to login using a non-existent user",
		"NeoDesk-Alarmregel: Fernhill proof."} {
		if !strings.Contains(got, want) {
			t.Errorf("ticket text %q lacks %q", got, want)
		}
	}
	if strings.Contains(got, "2026-12-07T") || !strings.Contains(got, "07.12.2026") {
		t.Errorf("ticket time not formatted for the reader: %q", got)
	}
	en := i18n.New("static/files/lang", "en")
	en.Load()
	if got := wazuhTicketText(en, ticket); !strings.HasPrefix(got, "Wazuh raised rule 5710 (level 5) on ndlab-linux (523280558) at ") {
		t.Errorf("English ticket text: %q", got)
	}
	// Without language files, and for a ticket queued before the parts
	// were sent, the English text stays
	if got := wazuhTicketText(nil, ticket); got != "English fallback" {
		t.Errorf("without a bundle: %q", got)
	}
	ticket.WazuhRule = ""
	if got := wazuhTicketText(b, ticket); got != "English fallback" {
		t.Errorf("an older queued ticket: %q", got)
	}
}
