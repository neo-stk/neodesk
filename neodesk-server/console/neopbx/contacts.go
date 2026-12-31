package neopbx

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/people"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Person is a console account as NeoPBX's lookup provider sees it.
type Person struct {
	ID       int64
	Username string
	Name     string
	Email    string
	Phone    string
}

// maxPeople bounds the accounts a lookup reads and answers.
const (
	maxScanned = 5000
	maxFound   = 10
)

// digits keeps the digits of a phone number as people write it.
func digits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// WithoutTrunkZero leaves out the "(0)" of a number written with its
// country, "+49 (0) 30 23125700": that 0 is dialed only inside the
// country. Italy's numbers keep their 0.
func WithoutTrunkZero(number string) string {
	number = strings.TrimSpace(number)
	country, plus := strings.CutPrefix(number, "+")
	if !plus {
		var zeros bool
		if country, zeros = strings.CutPrefix(number, "00"); !zeros {
			return number
		}
	}
	if strings.HasPrefix(strings.TrimSpace(country), "39") {
		return number
	}
	return strings.Replace(number, "(0)", "", 1)
}

// SamePhone reports whether a phone number as an account holds it (any
// spelling: "+49 30 23125700", "+49 (0) 30 23125700", "0049 30 23125700", "030 23125700")
// belongs to a number in E.164. A number written without its country
// ("030 ...") matches on the digits after its leading 0, at least six of
// them.
func SamePhone(stored, e164 string) bool {
	want := digits(e164)
	if want == "" || !strings.HasPrefix(strings.TrimSpace(e164), "+") {
		return false
	}
	trimmed := WithoutTrunkZero(stored)
	have := digits(trimmed)
	switch {
	case have == "":
		return false
	case strings.HasPrefix(trimmed, "+"):
		return have == want
	case strings.HasPrefix(have, "00"):
		return have[2:] == want
	case strings.HasPrefix(have, "0"):
		national := have[1:]
		return len(national) >= 6 && strings.HasSuffix(want, national) && len(want)-len(national) <= 3
	}
	return have == want
}

// displayName is how the console names an account.
func displayName(username, first, last string) string {
	if n := strings.TrimSpace(strings.TrimSpace(first) + " " + strings.TrimSpace(last)); n != "" {
		return n
	}
	return username
}

func notDisabled(db *store.DB) string {
	return db.Pick("(disabled IS NULL OR disabled = 0)", "(disabled IS NULL OR disabled = FALSE)")
}

func scanPeople(ctx context.Context, db *store.DB, where string, args ...any) ([]Person, error) {
	rows, err := db.Query(ctx, `SELECT id, username, COALESCE(first_name, ''), COALESCE(last_name, ''), COALESCE(email, ''), COALESCE(phone, '')
		FROM users WHERE `+notDisabled(db)+` AND `+where+` ORDER BY id LIMIT `+strconv.Itoa(maxScanned), args...)
	if err != nil {
		return nil, fmt.Errorf("neopbx: people: %w", err)
	}
	defer rows.Close()
	var out []Person
	for rows.Next() {
		var p Person
		var first, last string
		if err := rows.Scan(&p.ID, &p.Username, &first, &last, &p.Email, &p.Phone); err != nil {
			return nil, fmt.Errorf("neopbx: people: %w", err)
		}
		p.Name = displayName(p.Username, first, last)
		out = append(out, p)
	}
	return out, rows.Err()
}

// PeopleByPhone are the enabled accounts whose phone number is e164.
func PeopleByPhone(ctx context.Context, db *store.DB, e164 string) ([]Person, error) {
	all, err := scanPeople(ctx, db, "phone IS NOT NULL AND phone <> ''")
	if err != nil {
		return nil, err
	}
	var out []Person
	for _, p := range all {
		if SamePhone(p.Phone, e164) {
			out = append(out, p)
			if len(out) == maxFound {
				break
			}
		}
	}
	return out, nil
}

// PeopleByText are the enabled accounts whose user name, name or e-mail
// address holds q.
func PeopleByText(ctx context.Context, db *store.DB, q string) ([]Person, error) {
	like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(q)) + "%"
	holds := func(expr string) string {
		return store.FoldCaseSQL(db.Dialect(), `COALESCE(`+expr+`, '')`) + ` LIKE ? ESCAPE '\'`
	}
	all, err := scanPeople(ctx, db, "("+holds("username")+" OR "+holds(people.FullNameSQL("users"))+" OR "+holds("email")+")", like, like, like)
	if err != nil {
		return nil, err
	}
	if len(all) > maxFound {
		all = all[:maxFound]
	}
	return all, nil
}

// ValidE164 reports whether s is a number in E.164: a plus and 6 to 15
// digits.
func ValidE164(s string) bool {
	if !strings.HasPrefix(s, "+") || len(s) < 7 || len(s) > 16 {
		return false
	}
	return digits(s) == s[1:]
}
