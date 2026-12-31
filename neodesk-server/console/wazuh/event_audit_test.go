package wazuh

import (
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
)

func TestEventTargetSubscribesToTheAuditFeed(t *testing.T) {
	s := testService(t, nil)
	s.o.DataDir = t.TempDir()
	t.Cleanup(s.closeEventFile)
	q := eventQueue(t, s)
	ctx := t.Context()
	if err := auditlog.Ensure(ctx, s.o.DB); err != nil {
		t.Fatal(err)
	}
	log := auditlog.New(s.o.DB)
	if err := log.Write(ctx, 0, "server_started", "before startup of the feed", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := q.ForwardAudit(ctx); err != nil {
		t.Fatal(err)
	}
	c := connect(t, s, newFake(t))
	setEvents(t, s, c.ID, EventInput{Enabled: new(true)})
	if err := log.Write(ctx, 0, "integration_created", "webhook created", ""); err != nil {
		t.Fatal(err)
	}
	if err := log.Write(ctx, 0, "login_failed", "Attempted sign-in", ""); err != nil {
		t.Fatal(err)
	}
	if n, err := q.ForwardAudit(ctx); err != nil || n != 2 {
		t.Fatalf("audit feed read %d new entries: %v", n, err)
	}
	q.Step(ctx, nil, nil)
	lines := readEventFile(t, s.o.DataDir)
	if len(lines) != 2 {
		t.Fatalf("expected the new audit and sign-in events: %v", lines)
	}
	for i, typ := range []string{"audit.entry", "signin.failed"} {
		ev := checkedFields(t, lines[i])["event"].(map[string]any)
		if ev["type"] != typ {
			t.Fatalf("line %d is %q, want %q", i, ev["type"], typ)
		}
	}
}
