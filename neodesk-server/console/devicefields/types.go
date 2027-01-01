package devicefields

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// Field types.
const (
	TypeText     = "text"
	TypeLongText = "longtext"
	TypeNumber   = "number"
	TypeDate     = "date"
	TypeYesNo    = "yesno"
	TypeLink     = "link"
	TypeChoice   = "choice"
)

// Types are the field types in the order the console offers them.
var Types = []string{TypeText, TypeLongText, TypeNumber, TypeDate, TypeYesNo, TypeLink, TypeChoice}

// Limits. They are in the docs (website content/docs/console/device-fields.md).
const (
	// MaxFields is the most fields the server has of its own, and the most
	// each organization has.
	MaxFields = 50
	// MaxKey is the longest key, in bytes (keys are ASCII).
	MaxKey = 40
	// MaxLabel is the longest label and choice label, in characters.
	MaxLabel = 80
	// MaxHelp is the longest help text, in characters.
	MaxHelp = 300
	// MaxText is the longest value of a text field, in characters.
	MaxText = 200
	// MaxValue is the longest value of a long text or link field, in
	// characters.
	MaxValue = 2000
	// MaxChoices is the most values a choice list has.
	MaxChoices = 100
)

// Field is a field definition. OrgID is "" for a field of the whole
// server.
type Field struct {
	ID         int64           `json:"id"`
	OrgID      string          `json:"org_id"`
	Key        string          `json:"key"`
	Label      string          `json:"label"`
	Type       string          `json:"type"`
	Help       string          `json:"help"`
	Default    any             `json:"default"`
	Required   bool            `json:"required"`
	Restricted bool            `json:"restricted"`
	Personal   bool            `json:"personal"`
	Multiple   bool            `json:"multiple"`
	Choices    []Choice        `json:"choices"`
	Position   int64           `json:"position"`
	CreatedMS  httpx.MilliTime `json:"created_at"`
	UpdatedMS  httpx.MilliTime `json:"updated_at"`
	// KeptBy names the integration that writes the field's values, like
	// wazuh:<connection id>; "" for a field people keep. While its
	// integration keeps it, people can't change, delete or write it.
	KeptBy string `json:"kept_by,omitempty"`

	// stored is the default value in its stored form, "" for none.
	stored     string
	nextChoice int64
}

// Choice is one value of a choice field's list. Its id stays when it is
// renamed, so a rename renames it on every device.
type Choice struct {
	ID    int64  `json:"id"`
	Label string `json:"label"`
}

// DefaultStored is the default value in its stored form, "" for none.
func (f *Field) DefaultStored() string { return f.stored }

// choiceByID is the choice with the id, nil for none.
func (f *Field) choiceByID(id int64) *Choice {
	for i := range f.Choices {
		if f.Choices[i].ID == id {
			return &f.Choices[i]
		}
	}
	return nil
}

// choiceByLabel is the choice whose label is label in any letter case,
// nil for none.
func (f *Field) choiceByLabel(label string) *Choice {
	label = strings.TrimSpace(label)
	for i := range f.Choices {
		if strings.EqualFold(f.Choices[i].Label, label) {
			return &f.Choices[i]
		}
	}
	return nil
}

// Refusal is a request the package turns down: an HTTP status, a code the
// console's strings know as customfields.err_<code>, the English text and
// the values the text names.
type Refusal struct {
	Status  int
	Code    string
	English string
	Count   int
	Key     string
}

func (r *Refusal) Error() string { return r.English }

func refuse(status int, code, english string, args ...any) *Refusal {
	return &Refusal{Status: status, Code: code, English: fmt.Sprintf(english, args...)}
}

func bad(code, english string, args ...any) *Refusal {
	return refuse(http.StatusBadRequest, code, english, args...)
}

// IsRefusal returns the refusal err is, nil for another error.
func IsRefusal(err error) *Refusal {
	if r, ok := err.(*Refusal); ok {
		return r
	}
	return nil
}

var keyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// ValidKey reports whether key is a field key: a lowercase letter, then
// lowercase letters, digits and underscores, at most MaxKey long.
func ValidKey(key string) bool {
	return len(key) <= MaxKey && keyPattern.MatchString(key)
}

// chars is the length of s in characters.
func chars(s string) int { return utf8.RuneCountInString(s) }

// cleanText trims s and turns line breaks and tabs into spaces, for
// labels and one-line values.
func cleanText(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

// cleanLong trims s and keeps its line breaks as \n, for long text.
func cleanLong(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.Map(func(r rune) rune {
		if r == '\r' {
			return '\n'
		}
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}
