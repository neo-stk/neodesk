// Package restartnotices tells the person who restarted a device from a
// remote session when the device is back online.
//
// The remote session asks for it when it sends the restart: the web
// console's viewer for the account signed in (POST
// /api/devices/{id}/restart-notice), NeoDesk Desktop for the account it is
// signed in with when its restart dialog's mail box is ticked (POST
// /api/restart-notice). That is a watch on the device for the account.
//
// A device is back when the signal server saw it go offline after the
// watch began and then register again (the bus events peer_offline and
// peer_online), or when its app said in a signed heartbeat that the
// computer started after the watch began (peer_started). Being online
// alone means nothing: the device is online while it shuts down, and
// stays listed for the registration timeout after its last heartbeat. A
// device that restarts faster than that timeout is never offline for the
// server; only its app's start tells (#769). An app that doesn't report
// its start leaves such a watch unanswered.
//
// When the device is back, each account that watched it gets an entry in
// the console's bell (Notices), and a mail when it asked for one, in its
// language and with its times. A watch ends when the device is still
// online DownWithin after the restart was sent (the restart did not
// happen, and a later loss of its network is no restart), and waits Keep
// at most for a device that went offline; the bell keeps an entry as long.
//
// Watches and bell entries are short-lived values in the installation's
// key-value store (cluster.KV): shared by the instances of a cluster, in
// the process of a console that runs alone, which forgets them when it
// restarts.
package restartnotices

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/cluster"
	"github.com/neo-stk/neodesk/neodesk-server/events"
)

const (
	// DownWithin is how long after the restart was sent the device may
	// take to go offline.
	DownWithin = 30 * time.Minute
	// Keep is how long a watch waits for a device that went offline, and
	// how long the bell keeps the entry that it came back.
	Keep = 24 * time.Hour
	// maxWatchers is how many accounts may watch one device.
	maxWatchers = 20
	// maxNotices is how many entries the bell keeps per account.
	maxNotices = 20
	// sendTimeout is how long a mail may take.
	sendTimeout = time.Minute
	// eventBuffer is how many bus events may wait: a server start brings
	// every device online at once, and each costs one lookup.
	eventBuffer = 8192

	watchPrefix  = "restart-notice:watch:"
	noticePrefix = "restart-notice:back:"
)

// Why no mail will come, in the answer to a watch that asked for one.
const (
	// NoAddress: the account has no email address.
	NoAddress = "no_address"
	// MailOff: the console can't send mail.
	MailOff = "mail_off"
)

// KindBack is the kind of the bell's entries.
const KindBack = "restart_back"

// Back is what a mail says: the device that is back, when it was
// restarted and when it registered again.
type Back struct {
	DeviceID string
	// Device is the device's name, its ID when it has none.
	Device      string
	RestartedAt time.Time
	BackAt      time.Time
}

// Mailer sends the mails.
type Mailer interface {
	// Ready reports whether the console can send mail.
	Ready(ctx context.Context) bool
	// Address is the account's email address, "" for none.
	Address(ctx context.Context, userID int64) string
	// Send writes the mail for the account and sends it to the address.
	Send(ctx context.Context, userID int64, to string, b Back) error
}

// Logger takes the lines the service logs. *kit.Logger is one.
type Logger interface {
	Warn(args ...any)
	Error(args ...any)
}

// Options are the settings of a Service.
type Options struct {
	// KV holds the watches and the bell's entries. Nil keeps them in the
	// process.
	KV cluster.KV
	// Mail sends the mails. Nil sends none.
	Mail Mailer
	// DeviceName is a device's name, "" when it has none. Nil names none.
	DeviceName func(ctx context.Context, deviceID string) string
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// Logger takes what the service logs.
	Logger Logger
}

// Service keeps the watches and answers the devices that come back.
type Service struct {
	opts Options
	kv   cluster.KV
	// mu orders the changes this instance makes to a watch or an
	// account's entries; the store has no change in one step.
	mu sync.Mutex
	// background runs a mail's sending; the tests run it in place.
	background func(func())
}

// New makes a Service.
func New(opts Options) *Service {
	s := &Service{opts: opts, kv: opts.KV, background: func(f func()) { go f() }}
	if s.kv == nil {
		s.kv = cluster.NewMemKV()
	}
	return s
}

func (s *Service) now() time.Time {
	if s.opts.Now != nil {
		return s.opts.Now()
	}
	return time.Now()
}

// watcher is one account that waits for a device.
type watcher struct {
	User int64 `json:"user"`
	Mail bool  `json:"mail"`
	// At is when the restart was sent.
	At time.Time `json:"at"`
}

// watch is what the store holds per device.
type watch struct {
	// Down is set once the device went offline.
	Down     bool      `json:"down"`
	Watchers []watcher `json:"watchers"`
}

// live drops the watchers whose time is over and reports how long the
// newest of the rest has left: DownWithin while the device has not gone
// offline, Keep once it has.
func (w *watch) live(now time.Time) time.Duration {
	limit := DownWithin
	if w.Down {
		limit = Keep
	}
	w.Watchers = slices.DeleteFunc(w.Watchers, func(x watcher) bool { return now.Sub(x.At) >= limit })
	var left time.Duration
	for _, x := range w.Watchers {
		left = max(left, limit-now.Sub(x.At))
	}
	return left
}

func (s *Service) loadWatch(ctx context.Context, deviceID string) (*watch, bool, error) {
	raw, ok, err := s.kv.Get(ctx, watchPrefix+deviceID)
	if err != nil || !ok {
		return nil, false, err
	}
	var w watch
	if json.Unmarshal([]byte(raw), &w) != nil {
		return nil, false, nil
	}
	return &w, true, nil
}

// saveWatch stores the watch for as long as its newest watcher has left,
// and removes it when none is left.
func (s *Service) saveWatch(ctx context.Context, deviceID string, w *watch) error {
	left := w.live(s.now())
	if left <= 0 {
		return s.kv.Del(ctx, watchPrefix+deviceID)
	}
	raw, err := json.Marshal(w)
	if err != nil {
		return err
	}
	return s.kv.Set(ctx, watchPrefix+deviceID, string(raw), left)
}

// Request asks to tell an account when a device it restarted is back.
type Request struct {
	UserID   int64
	DeviceID string
	// Mail asks for a mail besides the bell's entry.
	Mail bool
}

// Answer says what the account will get.
type Answer struct {
	// Mail: a mail will come.
	Mail bool `json:"mail"`
	// Reason is why none will come although one was asked for: NoAddress
	// or MailOff.
	Reason string `json:"reason,omitempty"`
	// At is when the watch began, in whole milliseconds: the bell's entry
	// carries it as restarted_at, so whoever asked finds their entry.
	At time.Time `json:"-"`
}

// Watch begins to wait for the device for the account, from now. A watch
// the account had on the device is replaced. The answer says whether the
// mail that was asked for can come; the bell's entry comes either way.
func (s *Service) Watch(ctx context.Context, req Request) (Answer, error) {
	var answer Answer
	if req.Mail {
		switch {
		case s.opts.Mail == nil || !s.opts.Mail.Ready(ctx):
			answer.Reason = MailOff
		case s.opts.Mail.Address(ctx, req.UserID) == "":
			answer.Reason = NoAddress
		default:
			answer.Mail = true
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok, err := s.loadWatch(ctx, req.DeviceID)
	if err != nil {
		return Answer{}, err
	}
	if !ok {
		w = &watch{}
	}
	now := time.UnixMilli(s.now().UnixMilli()).UTC()
	answer.At = now
	w.live(now)
	w.Watchers = slices.DeleteFunc(w.Watchers, func(x watcher) bool { return x.User == req.UserID })
	if len(w.Watchers) == 0 {
		// Nobody waited: what the device did before this restart was sent
		// says nothing about it
		w.Down = false
	}
	if len(w.Watchers) >= maxWatchers {
		w.Watchers = w.Watchers[len(w.Watchers)-maxWatchers+1:]
	}
	w.Watchers = append(w.Watchers, watcher{User: req.UserID, Mail: answer.Mail, At: now})
	if err := s.saveWatch(ctx, req.DeviceID, w); err != nil {
		return Answer{}, err
	}
	return answer, nil
}

// Run answers the devices that go offline and come back until ctx ends.
// Only events this instance published are taken: in a cluster the
// instance that saw the device acts, on the watches all of them share.
// A nil bus does nothing.
func (s *Service) Run(ctx context.Context, bus *events.Bus) {
	if bus == nil {
		return
	}
	sub := bus.SubscribeBuffered("", eventBuffer)
	defer bus.Unsubscribe(sub)
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-sub.Ch:
			if !ok {
				return
			}
			if ev.Remote {
				continue
			}
			switch ev.Type {
			case events.EventPeerOffline:
				s.Offline(ctx, ev.Data["id"])
			case events.EventPeerOnline:
				s.Online(ctx, ev.Data["id"])
			case events.EventPeerStarted:
				if at, err := time.Parse(time.RFC3339Nano, ev.Data["started_at"]); err == nil {
					s.Started(ctx, ev.Data["id"], at)
				}
			}
		}
	}
}

// Offline notes that a watched device went offline.
func (s *Service) Offline(ctx context.Context, deviceID string) {
	if deviceID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok, err := s.loadWatch(ctx, deviceID)
	if err != nil {
		s.warn("Restart notice: reading the watch on "+deviceID+" failed:", err)
		return
	}
	if !ok || w.Down {
		return
	}
	// The watchers whose device stayed online too long are dropped first
	if w.live(s.now()) > 0 {
		w.Down = true
	}
	if err := s.saveWatch(ctx, deviceID, w); err != nil {
		s.warn("Restart notice: noting that "+deviceID+" went offline failed:", err)
	}
}

// Started tells the accounts that watch a device that it is back when
// the computer started after they began to watch, gone offline or not:
// a computer that restarts within the signal server's offline timeout is
// never offline for it. Watchers that began after that start keep
// waiting.
func (s *Service) Started(ctx context.Context, deviceID string, startedAt time.Time) {
	if deviceID == "" {
		return
	}
	s.mu.Lock()
	w, ok, err := s.loadWatch(ctx, deviceID)
	var back []watcher
	if err == nil && ok {
		w.live(s.now())
		var waiting []watcher
		for _, x := range w.Watchers {
			if x.At.Before(startedAt) {
				back = append(back, x)
			} else {
				waiting = append(waiting, x)
			}
		}
		if len(back) > 0 {
			// Taken in one step: of several instances only one answers
			_, ok, err = s.kv.Take(ctx, watchPrefix+deviceID)
			if err == nil && ok && len(waiting) > 0 {
				w.Watchers = waiting
				if saveErr := s.saveWatch(ctx, deviceID, w); saveErr != nil {
					s.warn("Restart notice: keeping the later watches on "+deviceID+" failed:", saveErr)
				}
			}
		}
	}
	s.mu.Unlock()
	if err != nil {
		s.warn("Restart notice: reading the watch on "+deviceID+" failed:", err)
		return
	}
	if !ok || len(back) == 0 {
		return
	}
	s.tell(ctx, deviceID, back, s.now())
}

// Online tells the accounts that watch a device that it is back, when it
// was offline since they began to. The watch ends with it.
func (s *Service) Online(ctx context.Context, deviceID string) {
	if deviceID == "" {
		return
	}
	s.mu.Lock()
	w, ok, err := s.loadWatch(ctx, deviceID)
	if err == nil && ok && w.Down {
		// Taken in one step: of several instances only one answers
		_, ok, err = s.kv.Take(ctx, watchPrefix+deviceID)
	}
	s.mu.Unlock()
	if err != nil {
		s.warn("Restart notice: reading the watch on "+deviceID+" failed:", err)
		return
	}
	if !ok || !w.Down {
		return
	}
	now := s.now()
	w.live(now)
	s.tell(ctx, deviceID, w.Watchers, now)
}

// tell gives each watcher the bell's entry that the device is back, and
// the mail it asked for.
func (s *Service) tell(ctx context.Context, deviceID string, watchers []watcher, now time.Time) {
	if len(watchers) == 0 {
		return
	}
	name := ""
	if s.opts.DeviceName != nil {
		name = s.opts.DeviceName(ctx, deviceID)
	}
	if name == "" {
		name = deviceID
	}
	for _, x := range watchers {
		b := Back{DeviceID: deviceID, Device: name, RestartedAt: x.At, BackAt: now}
		if err := s.addNotice(ctx, x.User, b); err != nil {
			s.warn("Restart notice: the bell's entry for "+deviceID+" was not kept:", err)
		}
		if x.Mail {
			s.sendMail(ctx, x.User, b)
		}
	}
}

// sendMail sends the mail in the background: the address is read now, so
// a mail goes to the address the account has when the device is back.
func (s *Service) sendMail(ctx context.Context, userID int64, b Back) {
	m := s.opts.Mail
	if m == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	s.background(func() {
		ctx, cancel := context.WithTimeout(ctx, sendTimeout)
		defer cancel()
		to := m.Address(ctx, userID)
		if to == "" {
			return
		}
		if err := m.Send(ctx, userID, to, b); err != nil {
			s.warn("Restart notice: the mail that "+b.DeviceID+" is back did not go out:", err)
		}
	})
}

func (s *Service) warn(what string, err error) {
	if s.opts.Logger != nil {
		s.opts.Logger.Warn(what, err)
	}
}

// Notice is an entry of the bell: a device the account restarted is back.
type Notice struct {
	// ID is "restart_back:<device>:<when it was back, Unix milliseconds>"
	ID       string `json:"id"`
	DeviceID string `json:"device_id"`
	// Device is the device's name, its ID when it has none.
	Device      string    `json:"device"`
	RestartedAt time.Time `json:"restarted_at"`
	BackAt      time.Time `json:"back_at"`
}

func (s *Service) loadNotices(ctx context.Context, userID int64) ([]Notice, error) {
	raw, ok, err := s.kv.Get(ctx, noticePrefix+strconv.FormatInt(userID, 10))
	if err != nil || !ok {
		return nil, err
	}
	var list []Notice
	if json.Unmarshal([]byte(raw), &list) != nil {
		return nil, nil
	}
	now := s.now()
	return slices.DeleteFunc(list, func(n Notice) bool { return now.Sub(n.BackAt) >= Keep }), nil
}

func (s *Service) addNotice(ctx context.Context, userID int64, b Back) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.loadNotices(ctx, userID)
	if err != nil {
		return err
	}
	n := Notice{
		ID:       KindBack + ":" + b.DeviceID + ":" + strconv.FormatInt(b.BackAt.UnixMilli(), 10),
		DeviceID: b.DeviceID, Device: b.Device, RestartedAt: b.RestartedAt, BackAt: b.BackAt,
	}
	list = append([]Notice{n}, list...)
	if len(list) > maxNotices {
		list = list[:maxNotices]
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return s.kv.Set(ctx, noticePrefix+strconv.FormatInt(userID, 10), string(raw), Keep)
}

// Notices are the bell's entries of the account, the newest first: the
// devices it restarted that came back in the last Keep.
func (s *Service) Notices(ctx context.Context, userID int64) ([]Notice, error) {
	if s == nil || userID == 0 {
		return nil, nil
	}
	return s.loadNotices(ctx, userID)
}
