package alertreading

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/humanize"
)

func fakeSay(texts map[string]string) func(string, ...string) string {
	return func(key string, pairs ...string) string {
		text := texts[key]
		for i := 0; i+1 < len(pairs); i += 2 {
			text = strings.ReplaceAll(text, "{"+pairs[i]+"}", pairs[i+1])
		}
		return text
	}
}

func TestText(t *testing.T) {
	de := fakeSay(map[string]string{
		"automation.type_cpu_usage": "CPU-Auslastung (%)",
		"automation.reading_gt":     "{metric}: {value}, über {threshold}",
		"automation.reading_lte":    "{metric}: {value}, höchstens {threshold}",
	})
	comma := func(v float64) string { return strings.Replace(strconv.FormatFloat(v, 'f', -1, 64), ".", ",", 1) }
	for _, c := range []struct {
		r    Reading
		want string
		ok   bool
	}{
		{Reading{Metric: "cpu_usage", Op: "gt", Value: 92.5, Threshold: 90}, "CPU-Auslastung (%): 92,5, über 90", true},
		{Reading{Metric: "cpu_usage", Op: ">", Value: 92.5, Threshold: 90}, "CPU-Auslastung (%): 92,5, über 90", true},
		{Reading{Metric: "battery", Op: "<=", Value: 3, Threshold: 5}, "battery: 3, höchstens 5", true},
		{Reading{Metric: "cpu_usage", Op: "between", Value: 1, Threshold: 2}, "", false},
		{Reading{Metric: "cpu_usage", Op: "lt", Value: 1, Threshold: 2}, "", false},
	} {
		got, ok := c.r.Text(de, comma)
		if got != c.want || ok != c.ok {
			t.Errorf("%+v: %q %v, want %q %v", c.r, got, ok, c.want, c.ok)
		}
	}
}

func TestDateText(t *testing.T) {
	en := fakeSay(map[string]string{
		"automation.reading_date_ahead":            "{field}: {date} ({days} left)",
		"automation.reading_date_today":            "{field}: {date} (today)",
		"automation.reading_date_past":             "{field}: {date} ({days} overdue)",
		"automation.reading_date_restricted":       "{field}: due within {days} (the date is restricted)",
		"automation.reading_date_restricted_today": "{field}: due today or earlier (the date is restricted)",
	})
	// A zone west of UTC: the date stays its day
	reader := humanize.ForAccount(humanize.Account{Language: "en", Zone: time.FixedZone("UTC-10", -10*3600)})
	for _, c := range []struct {
		r    DateReading
		want string
		ok   bool
	}{
		{DateReading{Field: "Warranty", Date: "2027-01-05", Left: 33, Days: 60}, "Warranty: 5 Jan 2027 (33 days left)", true},
		{DateReading{Field: "Warranty", Date: "2027-01-05", Left: 1, Days: 60}, "Warranty: 5 Jan 2027 (1 day left)", true},
		{DateReading{Field: "Warranty", Date: "2027-01-05", Left: 0, Days: 60}, "Warranty: 5 Jan 2027 (today)", true},
		{DateReading{Field: "Warranty", Date: "2027-01-05", Left: -2, Days: 0}, "Warranty: 5 Jan 2027 (2 days overdue)", true},
		{DateReading{Field: "Licence", Days: 30}, "Licence: due within 30 days (the date is restricted)", true},
		{DateReading{Field: "Licence", Days: 0}, "Licence: due today or earlier (the date is restricted)", true},
		{DateReading{Field: "Warranty", Date: "soon", Left: 1, Days: 1}, "", false},
	} {
		got, ok := c.r.Text(en, reader)
		if got != c.want || ok != c.ok {
			t.Errorf("%+v: %q %v, want %q %v", c.r, got, ok, c.want, c.ok)
		}
	}
}
