// Package alertreading writes what an alert rule saw in the reader's
// language: the measure's name, the value read and the rule's threshold,
// with the numbers in the reader's format ("CPU use (%): 92,5, above 90"),
// or a date field with its date and the days to it.
// The alert mails and the channel messages use it; the alert history
// keeps the stored message, which is English.
package alertreading

import (
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
)

// Reading is what a rule saw when it went off: the measure (the rule's
// condition type, "cpu_usage"), the value read, the comparison and the
// threshold.
type Reading struct {
	Metric           string
	Op               string
	Value, Threshold float64
}

// AllDisks is the measure of a rule on disk use that saw the used part of
// all disks together, from an app that doesn't tell its fullest disk.
const AllDisks = "disk_usage_all"

// ops are the comparisons by the names rules store them.
var ops = map[string]string{"gt": "gt", "gte": "gte", "lt": "lt", "lte": "lte", "eq": "eq", "neq": "neq",
	">": "gt", ">=": "gte", "<": "lt", "<=": "lte", "==": "eq", "=": "eq", "!=": "neq"}

// Keys are the language file keys a reading needs besides the measure's
// name (automation.type_<metric>).
var Keys = []string{"automation.reading_gt", "automation.reading_gte", "automation.reading_lt",
	"automation.reading_lte", "automation.reading_eq", "automation.reading_neq"}

// Text writes the reading with say, which gives a key's text with its
// {name} placeholders filled from name, value pairs ("" for a key the
// language lacks), and number, which writes a number for the reader. ok
// is false for a comparison it doesn't know or a language without the
// text; the caller then shows the stored message.
func (r Reading) Text(say func(key string, pairs ...string) string, number func(float64) string) (text string, ok bool) {
	op := ops[strings.ToLower(strings.TrimSpace(r.Op))]
	if op == "" {
		return "", false
	}
	key := "automation.type_" + r.Metric
	metric := say(key)
	if metric == "" || metric == key {
		metric = r.Metric
	}
	key = "automation.reading_" + op
	text = say(key, "metric", metric, "value", number(r.Value), "threshold", number(r.Threshold))
	if text == "" || text == key {
		return "", false
	}
	return text, true
}

// DateReading is what a date field rule saw: the field (its label, else
// its key), the date (YYYY-MM-DD, "" for a restricted field, whose date
// stays out of every message), the days from today to it (left, negative
// when past) and the rule's window in days.
type DateReading struct {
	Field, Date string
	Left, Days  int64
}

// DateKeys are the language file keys of a date reading.
var DateKeys = []string{"automation.reading_date_ahead", "automation.reading_date_today", "automation.reading_date_past",
	"automation.reading_date_restricted", "automation.reading_date_restricted_today"}

// Text writes the reading with say (as Reading.Text) and the reader's
// date and day formats. ok is false for a date it can't read or a
// language without the text.
func (r DateReading) Text(say func(key string, pairs ...string) string, reader humanize.Reader) (text string, ok bool) {
	days := func(n int64) string { return reader.Duration(time.Duration(n) * 24 * time.Hour) }
	var key string
	var pairs []string
	switch {
	case r.Date == "" && r.Days == 0:
		key, pairs = "automation.reading_date_restricted_today", []string{"field", r.Field}
	case r.Date == "":
		key, pairs = "automation.reading_date_restricted", []string{"field", r.Field, "days", days(r.Days)}
	default:
		at, err := time.Parse(time.DateOnly, r.Date)
		if err != nil {
			return "", false
		}
		// A day, not an instant: noon of it in the reader's zone keeps it
		// that day whatever the zone
		zone := reader.Zone()
		if zone == nil {
			zone = time.UTC
		}
		date := reader.Date(time.Date(at.Year(), at.Month(), at.Day(), 12, 0, 0, 0, zone))
		switch {
		case r.Left > 0:
			key, pairs = "automation.reading_date_ahead", []string{"field", r.Field, "date", date, "days", days(r.Left)}
		case r.Left < 0:
			key, pairs = "automation.reading_date_past", []string{"field", r.Field, "date", date, "days", days(-r.Left)}
		default:
			key, pairs = "automation.reading_date_today", []string{"field", r.Field, "date", date}
		}
	}
	text = say(key, pairs...)
	if text == "" || text == key {
		return "", false
	}
	return text, true
}

// WazuhReading is the Wazuh alert a rule of the type "Wazuh alert" raised
// an alert from: the Wazuh rule, its level, the device ("name (id)") or,
// for an agent linked to none, the agent's name, and the alert's
// description as Wazuh wrote it.
type WazuhReading struct {
	Rule        string
	Level       int
	Device      string
	Description string
}

// WazuhKeys are the language file keys of a Wazuh reading.
var WazuhKeys = []string{"wazuh_alerts.reading", "wazuh_alerts.reading_no_device"}

// Text writes the reading with say (as Reading.Text) and the reader's
// number format. ok is false for a language without the text.
func (r WazuhReading) Text(say func(key string, pairs ...string) string, reader humanize.Reader) (text string, ok bool) {
	key := "wazuh_alerts.reading"
	pairs := []string{"rule", r.Rule, "level", reader.Number(float64(r.Level), 0), "device", r.Device, "description", r.Description}
	if r.Device == "" {
		key = "wazuh_alerts.reading_no_device"
	}
	text = say(key, pairs...)
	if text == "" || text == key {
		return "", false
	}
	return text, true
}

// SecurityReading is what a security alert of the console was about: new
// devices, join requests, failed sign-ins or NeoDesk's own detections
// (About, as in the language file's keys), how many, and the names of the
// first ones. Of a detection the item is Detection's.
type SecurityReading struct {
	About string
	Count int
	Items []string
}

// AboutDetection is the About of NeoDesk's own detections.
const AboutDetection = "detection"

// Detection is the item of a detection: what was detected
// ("session_sweep") and the account, "" for none. Text writes it out in
// the reader's language.
func Detection(what, account string) string { return what + ":" + account }

// Text writes the reading with say (as Reading.Text) and the reader's
// number format: "New devices (3): PC-07 (123456789), PC-08 (987654321) and
// 1 more". ok is false for a language without the text.
func (r SecurityReading) Text(say func(key string, pairs ...string) string, reader humanize.Reader) (text string, ok bool) {
	items := r.Items
	if r.About == AboutDetection {
		items = make([]string, len(r.Items))
		for i, it := range r.Items {
			what, account, _ := strings.Cut(it, ":")
			items[i] = say("channels.msg.security_"+what, "subject", account)
		}
	}
	list := strings.Join(items, ", ")
	if more := r.Count - len(r.Items); more > 0 {
		list += " " + say("security_alerts.more", "count", reader.Number(float64(more), 0))
	}
	key := "security_alerts.message_" + r.About
	text = say(key, "count", reader.Number(float64(r.Count), 0), "list", list)
	if text == "" || text == key {
		return "", false
	}
	return text, true
}
