package alertreading

import (
	"encoding/json"

	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
)

// Stored is a reading as the alert history keeps it (alert_history.reading,
// JSON), so the summary mail of quiet hours and the Alerts tab can write
// it in their reader's language later: kind "metric" with the measure,
// comparison, value and threshold, or kind "date" with the field, the date
// ("" for a restricted field), the days left and the rule's window. The
// kinds "wazuh" and "security" are described at their fields.
type Stored struct {
	Kind      string   `json:"kind"`
	Metric    string   `json:"metric,omitempty"`
	Op        string   `json:"op,omitempty"`
	Value     *float64 `json:"value,omitempty"`
	Threshold *float64 `json:"threshold,omitempty"`
	Field     string   `json:"field,omitempty"`
	Date      string   `json:"date,omitempty"`
	Left      *int64   `json:"left,omitempty"`
	Days      *int64   `json:"days,omitempty"`
	// Kind "wazuh": the Wazuh rule, its level, the device (its name and
	// id) or agent and the alert's description
	WazuhRule   string `json:"wazuh_rule,omitempty"`
	Level       *int   `json:"level,omitempty"`
	Device      string `json:"device,omitempty"`
	Description string `json:"description,omitempty"`
	// Kind "security": what a security alert was about (new_device,
	// join_request, failed_signin, detection), how many there were and the
	// first of them by name (of a detection Detection's)
	About string   `json:"about,omitempty"`
	Count *int     `json:"count,omitempty"`
	Items []string `json:"items,omitempty"`
}

// Store is the security reading as alert_history keeps it.
func (r SecurityReading) Store() string {
	return encode(Stored{Kind: "security", About: r.About, Count: &r.Count, Items: r.Items})
}

// Store is the Wazuh reading as alert_history keeps it; "" for none.
func (r *WazuhReading) Store() string {
	if r == nil {
		return ""
	}
	level := r.Level
	return encode(Stored{Kind: "wazuh", WazuhRule: r.Rule, Level: &level, Device: r.Device, Description: r.Description})
}

// Store is the reading as alert_history keeps it; "" for none.
func (r *Reading) Store() string {
	if r == nil {
		return ""
	}
	value, threshold := r.Value, r.Threshold
	return encode(Stored{Kind: "metric", Metric: r.Metric, Op: r.Op, Value: &value, Threshold: &threshold})
}

// Store is the date reading as alert_history keeps it; "" for none.
func (r *DateReading) Store() string {
	if r == nil {
		return ""
	}
	left, days := r.Left, r.Days
	return encode(Stored{Kind: "date", Field: r.Field, Date: r.Date, Left: &left, Days: &days})
}

func encode(s Stored) string {
	b, err := json.Marshal(s)
	if err != nil {
		return ""
	}
	return string(b)
}

// TextOf writes a stored reading in the reader's language and formats,
// as Reading.Text and DateReading.Text do. ok is false for no reading, one
// it can't read, or a language without the text; the caller then shows
// the stored message.
func TextOf(stored string, say func(key string, pairs ...string) string, reader humanize.Reader) (text string, ok bool) {
	if stored == "" {
		return "", false
	}
	var s Stored
	if json.Unmarshal([]byte(stored), &s) != nil {
		return "", false
	}
	switch s.Kind {
	case "metric":
		if s.Metric == "" || s.Value == nil || s.Threshold == nil {
			return "", false
		}
		r := Reading{Metric: s.Metric, Op: s.Op, Value: *s.Value, Threshold: *s.Threshold}
		return r.Text(say, func(v float64) string { return reader.Number(v, 2) })
	case "date":
		if s.Field == "" || s.Left == nil || s.Days == nil {
			return "", false
		}
		return DateReading{Field: s.Field, Date: s.Date, Left: *s.Left, Days: *s.Days}.Text(say, reader)
	case "wazuh":
		if s.WazuhRule == "" || s.Level == nil {
			return "", false
		}
		return WazuhReading{Rule: s.WazuhRule, Level: *s.Level, Device: s.Device, Description: s.Description}.Text(say, reader)
	case "security":
		if s.About == "" || s.Count == nil {
			return "", false
		}
		return SecurityReading{About: s.About, Count: *s.Count, Items: s.Items}.Text(say, reader)
	}
	return "", false
}
