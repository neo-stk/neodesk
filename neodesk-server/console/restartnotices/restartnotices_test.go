package restartnotices

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/cluster"
	"github.com/neodeskapp/neodesk/neodesk-server/console/brandmail"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

// sentMail is a mail the fake mailer was asked to send.
type sentMail struct {
	user int64
	to   string
	back Back
}

// fakeMail is a Mailer with the addresses of accounts and a list of what
// it sent.
type fakeMail struct {
	off       bool
	addresses map[int64]string
	sent      []sentMail
}

func (m *fakeMail) Ready(context.Context) bool { return !m.off }

func (m *fakeMail) Address(_ context.Context, userID int64) string { return m.addresses[userID] }

func (m *fakeMail) Send(_ context.Context, userID int64, to string, b Back) error {
	m.sent = append(m.sent, sentMail{userID, to, b})
	return nil
}

// world is a service with a clock the test moves, a fake mailer and
// mails sent in place.
type world struct {
	*Service
	mail *fakeMail
	now  time.Time
}

func newWorld(kv cluster.KV) *world {
	w := &world{mail: &fakeMail{addresses: map[int64]string{7: "jana@example.com"}}, now: time.Date(2026, 12, 3, 21, 0, 0, 0, time.UTC)}
	w.Service = New(Options{
		KV: kv, Mail: w.mail,
		DeviceName: func(_ context.Context, id string) string {
			return map[string]string{"123456789": "Reception PC"}[id]
		},
		Now: func() time.Time { return w.now },
	})
	w.background = func(f func()) { f() }
	return w
}

func (w *world) after(d time.Duration) { w.now = w.now.Add(d) }

func (w *world) notices(t *testing.T, userID int64) []Notice {
	t.Helper()
	list, err := w.Notices(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func (w *world) watch(t *testing.T, userID int64, device string, mail bool) Answer {
	t.Helper()
	a, err := w.Watch(context.Background(), Request{UserID: userID, DeviceID: device, Mail: mail})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// A device that goes offline after the restart and registers again is
// back: the account gets the bell's entry and the mail it asked for, with
// the device's name and both times, once.
func TestBackAfterOfflineAndOnline(t *testing.T) {
	ctx := context.Background()
	w := newWorld(nil)
	started := w.now
	if a := w.watch(t, 7, "123456789", true); !a.Mail || a.Reason != "" || !a.At.Equal(started) {
		t.Fatalf("answer %+v", a)
	}
	w.after(40 * time.Second)
	w.Offline(ctx, "123456789")
	if len(w.notices(t, 7)) != 0 || len(w.mail.sent) != 0 {
		t.Fatal("told before the device was back")
	}
	w.after(90 * time.Second)
	w.Online(ctx, "123456789")

	list := w.notices(t, 7)
	if len(list) != 1 {
		t.Fatalf("%d bell entries, want 1", len(list))
	}
	n := list[0]
	if n.DeviceID != "123456789" || n.Device != "Reception PC" || !n.RestartedAt.Equal(started) || !n.BackAt.Equal(w.now) {
		t.Errorf("entry %+v", n)
	}
	if !strings.HasPrefix(n.ID, "restart_back:123456789:") {
		t.Errorf("id %q", n.ID)
	}
	if len(w.mail.sent) != 1 {
		t.Fatalf("%d mails, want 1", len(w.mail.sent))
	}
	m := w.mail.sent[0]
	if m.user != 7 || m.to != "jana@example.com" || m.back.Device != "Reception PC" || !m.back.RestartedAt.Equal(started) || !m.back.BackAt.Equal(w.now) {
		t.Errorf("mail %+v", m)
	}

	// The watch ended: the device going away and coming back again tells
	// nobody
	w.after(time.Minute)
	w.Offline(ctx, "123456789")
	w.after(time.Minute)
	w.Online(ctx, "123456789")
	if len(w.notices(t, 7)) != 1 || len(w.mail.sent) != 1 {
		t.Errorf("told twice: %d entries, %d mails", len(w.notices(t, 7)), len(w.mail.sent))
	}
}

// Online alone is no return: the device registers while it is still up,
// and another device's events are not this one's.
func TestOnlineAloneTellsNobody(t *testing.T) {
	ctx := context.Background()
	w := newWorld(nil)
	w.watch(t, 7, "123456789", true)
	w.Online(ctx, "123456789")
	w.Offline(ctx, "987654321")
	w.Online(ctx, "987654321")
	if len(w.notices(t, 7)) != 0 || len(w.mail.sent) != 0 {
		t.Fatalf("told without the device having been offline: %d entries, %d mails", len(w.notices(t, 7)), len(w.mail.sent))
	}
	// The watch still waits
	w.Offline(ctx, "123456789")
	w.Online(ctx, "123456789")
	if len(w.notices(t, 7)) != 1 {
		t.Fatal("the watch was lost")
	}
}

// Without the box ticked there is the bell's entry and no mail.
func TestNoMailUnlessAskedFor(t *testing.T) {
	ctx := context.Background()
	w := newWorld(nil)
	if a := w.watch(t, 7, "123456789", false); a.Mail || a.Reason != "" {
		t.Fatalf("answer %+v", a)
	}
	w.Offline(ctx, "123456789")
	w.Online(ctx, "123456789")
	if len(w.notices(t, 7)) != 1 || len(w.mail.sent) != 0 {
		t.Fatalf("%d entries, %d mails", len(w.notices(t, 7)), len(w.mail.sent))
	}
}

// The answer says why no mail will come, and none is sent then.
func TestWhyNoMail(t *testing.T) {
	ctx := context.Background()
	w := newWorld(nil)
	if a := w.watch(t, 8, "123456789", true); a.Mail || a.Reason != NoAddress {
		t.Errorf("an account without an address: %+v", a)
	}
	w.mail.off = true
	if a := w.watch(t, 7, "123456789", true); a.Mail || a.Reason != MailOff {
		t.Errorf("a console that sends no mail: %+v", a)
	}
	w.Offline(ctx, "123456789")
	w.Online(ctx, "123456789")
	if len(w.mail.sent) != 0 {
		t.Errorf("%d mails sent", len(w.mail.sent))
	}
	// Both still have their entry in the bell
	if len(w.notices(t, 7)) != 1 || len(w.notices(t, 8)) != 1 {
		t.Errorf("entries: %d and %d", len(w.notices(t, 7)), len(w.notices(t, 8)))
	}
}

// A device still online DownWithin after the restart did not restart: a
// later loss of its network is no return from it.
func TestStillOnlineEndsTheWatch(t *testing.T) {
	ctx := context.Background()
	w := newWorld(nil)
	w.watch(t, 7, "123456789", true)
	w.after(DownWithin + time.Second)
	w.Offline(ctx, "123456789")
	w.after(time.Minute)
	w.Online(ctx, "123456789")
	if len(w.notices(t, 7)) != 0 || len(w.mail.sent) != 0 {
		t.Fatalf("told about a device that stayed online: %d entries, %d mails", len(w.notices(t, 7)), len(w.mail.sent))
	}

	// Just inside the time it counts
	w.watch(t, 7, "123456789", true)
	w.after(DownWithin - time.Second)
	w.Offline(ctx, "123456789")
	w.after(time.Minute)
	w.Online(ctx, "123456789")
	if len(w.notices(t, 7)) != 1 {
		t.Fatal("a device that went offline in time was not answered")
	}
}

// A device that went offline is waited for until Keep is over, and no
// longer.
func TestWaitsKeepForADeviceThatWentOffline(t *testing.T) {
	ctx := context.Background()
	w := newWorld(nil)
	w.watch(t, 7, "123456789", true)
	w.after(time.Minute)
	w.Offline(ctx, "123456789")
	w.after(Keep - 2*time.Minute)
	w.Online(ctx, "123456789")
	if len(w.notices(t, 7)) != 1 || len(w.mail.sent) != 1 {
		t.Fatalf("back after hours: %d entries, %d mails", len(w.notices(t, 7)), len(w.mail.sent))
	}

	w = newWorld(nil)
	w.watch(t, 7, "123456789", true)
	w.after(time.Minute)
	w.Offline(ctx, "123456789")
	w.after(Keep)
	w.Online(ctx, "123456789")
	if len(w.notices(t, 7)) != 0 || len(w.mail.sent) != 0 {
		t.Fatalf("told after the watch was over: %d entries, %d mails", len(w.notices(t, 7)), len(w.mail.sent))
	}
}

// Everyone who watches a device hears of it, each with their own choice;
// an account's second watch replaces its first.
func TestSeveralAccounts(t *testing.T) {
	ctx := context.Background()
	w := newWorld(nil)
	w.mail.addresses[9] = "ben@example.com"
	w.watch(t, 7, "123456789", false)
	w.watch(t, 9, "123456789", true)
	w.after(time.Second)
	second := w.now
	w.watch(t, 7, "123456789", true)
	w.Offline(ctx, "123456789")
	w.Online(ctx, "123456789")
	if got := w.notices(t, 7); len(got) != 1 || !got[0].RestartedAt.Equal(second) {
		t.Errorf("account 7: %+v", got)
	}
	if len(w.notices(t, 9)) != 1 {
		t.Errorf("account 9 has %d entries", len(w.notices(t, 9)))
	}
	if len(w.mail.sent) != 2 {
		t.Errorf("%d mails, want one each", len(w.mail.sent))
	}
}

// A device without a name is called by its ID.
func TestADeviceWithoutAName(t *testing.T) {
	ctx := context.Background()
	w := newWorld(nil)
	w.watch(t, 7, "555000111", false)
	w.Offline(ctx, "555000111")
	w.Online(ctx, "555000111")
	if got := w.notices(t, 7); len(got) != 1 || got[0].Device != "555000111" {
		t.Fatalf("%+v", got)
	}
}

// The bell keeps an entry for Keep, the newest first, maxNotices at most.
func TestTheBellsEntries(t *testing.T) {
	ctx := context.Background()
	w := newWorld(nil)
	for _, id := range []string{"111111111", "222222222"} {
		w.watch(t, 7, id, false)
		w.Offline(ctx, id)
		w.after(time.Minute)
		w.Online(ctx, id)
	}
	got := w.notices(t, 7)
	if len(got) != 2 || got[0].DeviceID != "222222222" || got[1].DeviceID != "111111111" {
		t.Fatalf("%+v", got)
	}
	if len(w.notices(t, 8)) != 0 {
		t.Error("another account sees them")
	}
	w.after(Keep - 30*time.Second)
	if got := w.notices(t, 7); len(got) != 1 || got[0].DeviceID != "222222222" {
		t.Errorf("after the first one's time: %+v", got)
	}
	w.after(time.Minute)
	if got := w.notices(t, 7); len(got) != 0 {
		t.Errorf("after both: %+v", got)
	}

	w = newWorld(nil)
	for i := 0; i < maxNotices+3; i++ {
		w.watch(t, 7, "123456789", false)
		w.Offline(ctx, "123456789")
		w.after(time.Second)
		w.Online(ctx, "123456789")
	}
	if got := w.notices(t, 7); len(got) != maxNotices || !got[0].BackAt.Equal(w.now) {
		t.Errorf("%d entries, the newest from %v", len(got), got[0].BackAt)
	}
}

// Two instances share the watches: the one that sees the device come back
// answers a watch the other took, and only one of them answers.
func TestInstancesShareTheWatches(t *testing.T) {
	ctx := context.Background()
	kv := cluster.NewMemKV()
	a, b := newWorld(kv), newWorld(kv)
	a.watch(t, 7, "123456789", true)
	b.Offline(ctx, "123456789")
	b.Online(ctx, "123456789")
	a.Online(ctx, "123456789")
	if len(a.mail.sent)+len(b.mail.sent) != 1 || len(b.mail.sent) != 1 {
		t.Fatalf("mails: %d by the first, %d by the second", len(a.mail.sent), len(b.mail.sent))
	}
	if len(a.notices(t, 7)) != 1 {
		t.Errorf("%d entries", len(a.notices(t, 7)))
	}
}

// Run takes the signal server's events from the bus, and leaves those
// another instance published to that instance.
func TestRunFollowsTheBus(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := newWorld(nil)
	bus := events.NewBus()
	done := make(chan struct{})
	go func() { w.Run(ctx, bus); close(done) }()
	waitFor(t, func() bool { return bus.Count() == 1 })

	w.watch(t, 7, "123456789", false)
	bus.Publish(events.Event{Type: events.EventPeerOffline, Data: map[string]string{"id": "123456789"}})
	bus.Publish(events.Event{Type: events.EventPeerOnline, Data: map[string]string{"id": "123456789", "status": "online"}})
	waitFor(t, func() bool { return len(w.notices(t, 7)) == 1 })
	cancel()
	<-done
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out")
}

// The mail names the device, both times in the reader's zone and format,
// and opens the device in the console; without the console's address it
// has no button.
func TestBuildMail(t *testing.T) {
	texts := map[string]string{
		"mail.restart_back.subject":         "{device} is back online",
		"mail.restart_back.preheader":       "The device you restarted is connected again.",
		"mail.restart_back.heading":         "{device} is back online",
		"mail.restart_back.lead":            "You restarted {device} from a remote session.",
		"mail.restart_back.label_restarted": "Restarted",
		"mail.restart_back.label_back":      "Back online",
		"mail.restart_back.why":             "You asked for it.",
		"automation.device_id":              "Device ID",
		"mail.alert.button":                 "Open the device",
	}
	tr := func(key string, vars map[string]any) string {
		text, ok := texts[key]
		if !ok {
			t.Errorf("no text %s", key)
		}
		for k, v := range vars {
			text = strings.ReplaceAll(text, "{"+k+"}", v.(string))
		}
		return text
	}
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	f := MailFacts{
		Back: Back{DeviceID: "123 456", Device: "Reception PC",
			RestartedAt: time.Date(2026, 12, 3, 20, 56, 0, 0, time.UTC), BackAt: time.Date(2026, 12, 3, 21, 0, 0, 0, time.UTC)},
		Reader: brandmail.In(berlin), Base: "https://desk.example.com",
	}
	m := BuildMail(tr, "en", f)
	if m.Subject != "Reception PC is back online" || m.Heading != m.Subject || !strings.Contains(m.Lead, "Reception PC") {
		t.Errorf("subject %q, heading %q, lead %q", m.Subject, m.Heading, m.Lead)
	}
	if m.Link != "https://desk.example.com/devices?open=123+456" || m.Button != "Open the device" {
		t.Errorf("button %q to %q", m.Button, m.Link)
	}
	if len(m.Facts) != 3 || m.Facts[0].Value != "123 456" ||
		!strings.Contains(m.Facts[1].Value, "21:56") || !strings.Contains(m.Facts[2].Value, "22:00") {
		t.Errorf("facts %+v", m.Facts)
	}
	if !m.Automatic || m.Unsubscribe != "" || m.Why == "" {
		t.Errorf("automatic %v, unsubscribe %q, why %q", m.Automatic, m.Unsubscribe, m.Why)
	}
	f.Base = ""
	if m := BuildMail(tr, "en", f); m.Link != "" || m.Button != "" {
		t.Errorf("a button without the console's address: %q %q", m.Button, m.Link)
	}
}

// A computer that restarts within the signal server's offline timeout is
// never offline for it; its app's report that it started after the
// restart was sent makes it back. A start before the watch began, or one
// that only a later watcher waits past, tells nobody else (#769).
func TestBackAfterAStartWithoutGoingOffline(t *testing.T) {
	ctx := context.Background()
	w := newWorld(nil)
	restarted := w.now
	w.watch(t, 7, "123456789", true)
	// A start from before the restart: the computer is still up
	w.Started(ctx, "123456789", restarted.Add(-time.Hour))
	if len(w.notices(t, 7)) != 0 {
		t.Fatal("a start before the restart counted")
	}
	w.after(20 * time.Second)
	w.watch(t, 8, "123456789", false)
	w.after(5 * time.Second)
	w.Started(ctx, "123456789", restarted.Add(10*time.Second))

	list := w.notices(t, 7)
	if len(list) != 1 || !list[0].RestartedAt.Equal(restarted) || !list[0].BackAt.Equal(w.now) {
		t.Fatalf("bell entries %+v, want one for the restart", list)
	}
	if len(w.mail.sent) != 1 || w.mail.sent[0].user != 7 {
		t.Fatalf("mails %+v, want one to account 7", w.mail.sent)
	}
	// Account 8 sent its restart after that start: it keeps waiting
	if len(w.notices(t, 8)) != 0 {
		t.Fatal("a watcher that began after the start was told")
	}
	w.after(30 * time.Second)
	w.Started(ctx, "123456789", w.now.Add(-5*time.Second))
	if got := w.notices(t, 8); len(got) != 1 {
		t.Fatalf("account 8 after the next start: %+v", got)
	}
	// Both watches ended
	w.Started(ctx, "123456789", w.now)
	if len(w.notices(t, 7)) != 1 || len(w.notices(t, 8)) != 1 {
		t.Error("told twice")
	}
}

// Run takes the bus event peer_started with its time.
func TestRunTakesStarts(t *testing.T) {
	w := newWorld(nil)
	w.watch(t, 7, "123456789", false)
	bus := events.NewBus()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx, bus); close(done) }()
	defer func() { stop(); <-done }()
	at := w.now.Add(15 * time.Second).Format("2006-01-02T15:04:05.000Z07:00")
	deadline := time.Now().Add(15 * time.Second)
	for len(w.notices(t, 7)) == 0 && time.Now().Before(deadline) {
		bus.Publish(events.Event{Type: events.EventPeerStarted, Data: map[string]string{"id": "123456789", "started_at": at}})
		time.Sleep(20 * time.Millisecond)
	}
	if len(w.notices(t, 7)) != 1 {
		t.Fatal("peer_started did not count")
	}
}
