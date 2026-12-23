package alerts

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"
)

// On the first real server a failed login's alert (5710, level 5) raised
// a NeoDesk alert, and the brute-force alert seconds later (5712, level
// 10) raised nothing: the rule's cooldown counted per device only. It
// counts per rule, device (or agent) and Wazuh rule (W81), and a held
// alert says which rule held it and how long after its last alert.
func TestWazuhCooldownCountsPerWazuhRule(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		id := w.rule(WazuhRule{MinLevel: 5, Unlinked: true}, nil)
		login := func(alertID, device, rule string, level int) WazuhAlert {
			a := wazuhAlert(alertID, device, level)
			a.RuleID = rule
			return a
		}
		if n := w.raise(login("1.1", "100000001", "5710", 5)); n != 1 {
			t.Fatalf("the first alert raised %d", n)
		}
		if n := w.raise(login("1.2", "100000001", "5712", 10)); n != 1 {
			t.Fatalf("the brute-force alert after the login alert raised %d, want 1", n)
		}
		if n := w.raise(login("1.3", "", "5710", 5), login("1.4", "", "5712", 10)); n != 2 {
			t.Fatalf("two Wazuh rules on an agent without a device raised %d, want 2", n)
		}
		again := login("1.5", "100000001", "5710", 5)
		again.RowID = 99
		n, held, err := w.engine.RaiseWazuhHeld(context.Background(), []WazuhAlert{again})
		if err != nil || n != 0 {
			t.Fatalf("the same Wazuh rule within the cooldown raised %d (%v)", n, err)
		}
		h, ok := held[99]
		if !ok || h.RuleName == "" || h.AfterMS < 0 || h.AfterMS > 60_000 {
			t.Fatalf("held back: %+v %v, want the rule's name and the time since its alert", held, ok)
		}
		_ = id
	})
}

// The alert names the device by its name with its id in brackets (on the
// first real server the history and the ticket showed the bare id), and
// keeps a reading the readers write in their own language.
func TestWazuhAlertNamesTheDeviceAndKeepsItsReading(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		w.rule(WazuhRule{MinLevel: 5}, nil)
		a := wazuhAlert("2.1", "100000001", 10)
		a.DeviceName = "ndlab-linux"
		if n := w.raise(a); n != 1 {
			t.Fatalf("raised %d", n)
		}
		var message, reading string
		if err := w.db.QueryRow(context.Background(), `SELECT message, COALESCE(reading, '') FROM alert_history WHERE source = 'wazuh'`).Scan(&message, &reading); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(message, "on ndlab-linux (100000001): ") {
			t.Errorf("message: %q", message)
		}
		if reading != `{"kind":"wazuh","wazuh_rule":"5763","level":10,"device":"ndlab-linux (100000001)","description":"sshd: brute force trying to get access to the system."}` {
			t.Errorf("reading: %s", reading)
		}
	})
}

// Two rules on one alert: one raises, the other is in its cooldown. The
// row names the rule that raised; it isn't "held back".
func TestWazuhRaisedByOneRuleIsNotHeldBack(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		// The rule in its cooldown comes first, so it is asked first
		w.rule(WazuhRule{MinLevel: 5}, nil)
		w.rule(WazuhRule{MinLevel: 12}, nil)
		first := wazuhAlert("3.1", "100000001", 10)
		if n := w.raise(first); n != 1 {
			t.Fatalf("the level-10 alert raised %d, want 1 (the low rule)", n)
		}
		high := wazuhAlert("3.2", "100000001", 12)
		high.RowID = 77
		n, held, err := w.engine.RaiseWazuhHeld(context.Background(), []WazuhAlert{high})
		if err != nil || n != 1 {
			t.Fatalf("the level-12 alert raised %d (%v), want 1 (the high rule)", n, err)
		}
		if h := held[77]; h.RaisedBy == "" || h.RuleName != "" || h.AfterMS != 0 {
			t.Fatalf("row of an alert one rule raised: %+v, want the raising rule only", h)
		}
	})
}

// A manager may be named like a rule's part of the key ("r5710"): its
// alerts don't count for the cooldown of Wazuh rule 5710.
func TestWazuhCooldownKeyDoesNotMatchAManagerNamedLikeARule(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		w.rule(WazuhRule{MinLevel: 5}, nil)
		other := wazuhAlert("4.1", "100000001", 10)
		other.RuleID, other.Manager = "5712", "r5710"
		if n := w.raise(other); n != 1 {
			t.Fatalf("the alert of manager r5710 raised %d", n)
		}
		login := wazuhAlert("4.2", "100000001", 10)
		login.RuleID = "5710"
		if n := w.raise(login); n != 1 {
			t.Fatalf("Wazuh rule 5710 after an alert of manager r5710 raised %d, want 1", n)
		}
	})
}

// An alert the reader found late raises with its cooldown counted from
// when it happened: an alert that just arrived for the same device or
// agent still raises. A second late find stays quiet, and one that
// happened minutes ago holds the next alert back like any other.
func TestWazuhCooldownOfALateFindCountsFromItsOwnTime(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		w.rule(WazuhRule{MinLevel: 5, Unlinked: true}, map[string]any{"cooldown_secs": 900})
		for i, device := range []string{"100000001", ""} {
			at := func(id string, ago time.Duration, late bool) WazuhAlert {
				a := wazuhAlert(strconv.Itoa(i)+"."+id, device, 10)
				a.TimeMS, a.Late = time.Now().Add(-ago).UnixMilli(), late
				return a
			}
			if n := w.raise(at("1", 50*time.Minute, true)); n != 1 {
				t.Fatalf("device %q: the late find raised %d", device, n)
			}
			if n := w.raise(at("2", 40*time.Minute, true)); n != 0 {
				t.Errorf("device %q: a second late find raised %d", device, n)
			}
			if n := w.raise(at("3", 0, false)); n != 1 {
				t.Errorf("device %q: an alert that just arrived raised %d after a late find", device, n)
			}
			if n := w.raise(at("4", 0, false)); n != 0 {
				t.Errorf("device %q: the next alert within the cooldown raised %d", device, n)
			}
		}
		recent := wazuhAlert("9.1", "100000002", 10)
		recent.TimeMS, recent.Late = time.Now().Add(-5*time.Minute).UnixMilli(), true
		next := wazuhAlert("9.2", "100000002", 10)
		if n := w.raise(recent, next); n != 1 {
			t.Errorf("a late find of five minutes ago and an alert now raised %d, want 1", n)
		}
	})
}
