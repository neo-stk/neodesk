package devicefields

import (
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ChoiceSeparator separates the values of a choice field that holds
// several in text (CSV, the command line, the audit log). Choice labels
// can't contain it.
const ChoiceSeparator = ";"

// Parsed is a value in its stored form. Empty is a value that clears the
// field.
type Parsed struct {
	Stored string
	Num    *float64
	Empty  bool
}

// dayMS is a day in milliseconds.
const dayMS = 24 * 60 * 60 * 1000

// Parse checks a value given for the field and returns its stored form.
// v is what JSON gave (text, a number, true or false, a list, null) or
// text from CSV or the command line. null, "" and an empty list clear.
func (f *Field) Parse(v any) (Parsed, error) {
	p, err := f.parse(v)
	if r := IsRefusal(err); r != nil && r.Key == "" {
		r.Key = f.Key
	}
	return p, err
}

func (f *Field) parse(v any) (Parsed, error) {
	if isEmptyInput(v) {
		return Parsed{Empty: true}, nil
	}
	switch f.Type {
	case TypeText:
		s, ok := textInput(v)
		if !ok {
			return Parsed{}, f.misfit("text")
		}
		s = cleanText(s)
		if s == "" {
			return Parsed{Empty: true}, nil
		}
		if chars(s) > MaxText {
			return Parsed{}, bad("value_too_long", "%s takes at most %d characters", f.Label, MaxText)
		}
		return Parsed{Stored: s}, nil
	case TypeLongText:
		s, ok := textInput(v)
		if !ok {
			return Parsed{}, f.misfit("text")
		}
		s = cleanLong(s)
		if s == "" {
			return Parsed{Empty: true}, nil
		}
		if chars(s) > MaxValue {
			return Parsed{}, bad("value_too_long", "%s takes at most %d characters", f.Label, MaxValue)
		}
		return Parsed{Stored: s}, nil
	case TypeLink:
		s, ok := v.(string)
		if !ok {
			return Parsed{}, f.misfit("a link")
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return Parsed{Empty: true}, nil
		}
		if chars(s) > MaxValue {
			return Parsed{}, bad("value_too_long", "%s takes at most %d characters", f.Label, MaxValue)
		}
		if !validLink(s) {
			return Parsed{}, f.misfit("a link that starts with http:// or https://")
		}
		return Parsed{Stored: s}, nil
	case TypeNumber:
		n, ok := numberInput(v)
		if !ok {
			return Parsed{}, f.misfit("a number")
		}
		return Parsed{Stored: FormatNumber(n), Num: &n}, nil
	case TypeDate:
		s, ok := v.(string)
		if !ok {
			return Parsed{}, f.misfit("a date (2026-12-31)")
		}
		day, ok := ParseDate(s)
		if !ok {
			return Parsed{}, f.misfit("a date (2026-12-31)")
		}
		n := float64(day)
		return Parsed{Stored: strings.TrimSpace(s), Num: &n}, nil
	case TypeYesNo:
		b, ok := yesNoInput(v)
		if !ok {
			return Parsed{}, f.misfit("yes or no")
		}
		n := 0.0
		if b {
			n = 1
		}
		return Parsed{Stored: strconv.FormatBool(b), Num: &n}, nil
	case TypeChoice:
		return f.parseChoice(v)
	}
	return Parsed{}, bad("bad_type", "unknown field type %s", f.Type)
}

// misfit is the refusal of a value that does not fit the field's type.
func (f *Field) misfit(want string) *Refusal {
	r := bad("value_misfit", "%s takes %s", f.Label, want)
	r.Key = f.Key
	return r
}

func isEmptyInput(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(t) == ""
	case []any:
		return len(t) == 0
	case []string:
		return len(t) == 0
	}
	return false
}

// textInput is v as text: text itself, a number as Go formats it.
func textInput(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case float64:
		return FormatNumber(t), true
	case int:
		return strconv.Itoa(t), true
	case int64:
		return strconv.FormatInt(t, 10), true
	}
	return "", false
}

func numberInput(v any) (float64, bool) {
	var n float64
	switch t := v.(type) {
	case float64:
		n = t
	case int:
		n = float64(t)
	case int64:
		n = float64(t)
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err != nil {
			return 0, false
		}
		n = parsed
	default:
		return 0, false
	}
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, false
	}
	return n, true
}

func yesNoInput(v any) (bool, bool) {
	switch t := v.(type) {
	case bool:
		return t, true
	case float64:
		if t == 1 || t == 0 {
			return t == 1, true
		}
	case string:
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "true", "yes", "1", "y":
			return true, true
		case "false", "no", "0", "n":
			return false, true
		}
	}
	return false, false
}

// FormatNumber is a number as values keep it: without exponent and
// without trailing zeros.
func FormatNumber(n float64) string {
	return strconv.FormatFloat(n, 'f', -1, 64)
}

// ParseDate reads a date given as 2026-12-31 and returns its days since
// 1970.
func ParseDate(s string) (int64, bool) {
	t, err := time.Parse("2006-01-02", strings.TrimSpace(s))
	if err != nil {
		return 0, false
	}
	return t.UnixMilli() / dayMS, true
}

// DateOfDay is the date of a day since 1970 as 2026-12-31.
func DateOfDay(day int64) string {
	return time.UnixMilli(day * dayMS).UTC().Format("2006-01-02")
}

func validLink(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

// parseChoice reads one label, or for a field that holds several a list
// of labels or labels separated by ChoiceSeparator. A label matches in
// any letter case. The stored form is the ids in the list's order.
func (f *Field) parseChoice(v any) (Parsed, error) {
	var labels []string
	switch t := v.(type) {
	case string:
		if f.Multiple {
			labels = strings.Split(t, ChoiceSeparator)
		} else {
			labels = []string{t}
		}
	case []string:
		labels = t
	case []any:
		for _, item := range t {
			s, ok := item.(string)
			if !ok {
				return Parsed{}, f.misfit("values of its list")
			}
			labels = append(labels, s)
		}
	default:
		return Parsed{}, f.misfit("values of its list")
	}
	picked := map[int64]bool{}
	for _, label := range labels {
		if strings.TrimSpace(label) == "" {
			continue
		}
		c := f.choiceByLabel(label)
		if c == nil {
			r := bad("value_not_a_choice", "%s has no value %q", f.Label, strings.TrimSpace(label))
			r.Key = f.Key
			return Parsed{}, r
		}
		picked[c.ID] = true
	}
	if len(picked) == 0 {
		return Parsed{Empty: true}, nil
	}
	if !f.Multiple && len(picked) > 1 {
		return Parsed{}, f.misfit("one value of its list")
	}
	var ids []string
	var first int64
	for _, c := range f.Choices {
		if picked[c.ID] {
			if first == 0 {
				first = c.ID
			}
			ids = append(ids, strconv.FormatInt(c.ID, 10))
		}
	}
	p := Parsed{Stored: strings.Join(ids, ",")}
	if !f.Multiple {
		n := float64(first)
		p.Num = &n
	}
	return p, nil
}

// choiceIDs reads the ids of a stored choice value.
func choiceIDs(stored string) []int64 {
	var out []int64
	for _, part := range strings.Split(stored, ",") {
		if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil {
			out = append(out, id)
		}
	}
	return out
}

// Value is a stored value as JSON gives it: text for text, long text,
// link, date and a single choice; a number; true or false; a list of
// labels for a choice field that holds several. A choice whose value was
// removed from the list is left out. nil for "".
func (f *Field) Value(stored string) any {
	if stored == "" {
		return nil
	}
	switch f.Type {
	case TypeNumber:
		n, err := strconv.ParseFloat(stored, 64)
		if err != nil {
			return stored
		}
		return n
	case TypeYesNo:
		return stored == "true"
	case TypeChoice:
		labels := f.labels(stored)
		if f.Multiple {
			if labels == nil {
				return nil
			}
			return labels
		}
		if len(labels) == 0 {
			return nil
		}
		return labels[0]
	}
	return stored
}

func (f *Field) labels(stored string) []string {
	var labels []string
	for _, id := range choiceIDs(stored) {
		if c := f.choiceByID(id); c != nil {
			labels = append(labels, c.Label)
		}
	}
	return labels
}

// Text is a stored value as text, the form CSV, the command line, the
// search and the audit log use: a choice by its labels separated by "; ".
func (f *Field) Text(stored string) string {
	if f.Type == TypeChoice {
		return strings.Join(f.labels(stored), ChoiceSeparator+" ")
	}
	return stored
}

// fits reports whether a stored value of another field (from) fits this
// field's type and list, and returns it in this field's stored form.
func (f *Field) fits(from *Field, stored string) (Parsed, bool) {
	var input any = from.Text(stored)
	if from.Type == TypeChoice && from.Multiple {
		input = from.labels(stored)
	}
	p, err := f.Parse(input)
	if err != nil {
		return Parsed{}, false
	}
	return p, true
}
