package backup

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
)

// Missing is a table or a part a full backup could not read while it could
// read the rest.
type Missing struct {
	Table string `json:"table,omitempty"`
	// Part is the entry of the archive, for a folder the start of its
	// entries.
	Part   string `json:"part,omitempty"`
	Reason string `json:"reason"`
}

// Name is the table or the part.
func (m Missing) Name() string { return cmp.Or(m.Table, m.Part) }

// IncompleteError is the error of a full backup that holds everything but
// Missing. CreateFullBackup returns it together with the archive.
type IncompleteError struct {
	Missing []Missing
	// File is where the archive was kept, "" when it was not.
	File string
}

func (e *IncompleteError) Error() string {
	items := make([]string, len(e.Missing))
	for i, m := range e.Missing {
		items[i] = m.Name() + " (" + m.Reason + ")"
	}
	text := "the backup is incomplete, it lacks " + strings.Join(items, ", ")
	if e.File != "" {
		text += ". It is kept as " + e.File
	}
	return text
}

// Lost is what a restore of the backup can't bring back. A damaged table also
// keeps SQLite from copying the database file, but a restore takes the other
// tables from the dump, so the file is no further loss then.
func (e *IncompleteError) Lost() []Missing {
	if !slices.ContainsFunc(e.Missing, func(m Missing) bool { return m.Table != "" }) {
		return e.Missing
	}
	return slices.DeleteFunc(slices.Clone(e.Missing), func(m Missing) bool { return m.Part == serverDBEntry })
}

// incompleteSuffix ends the name of an incomplete archive.
const incompleteSuffix = "-incomplete.tar.gz"

// coreTables are named first where tables are missing: accounts, devices
// and the audit log. Every server since 4.0.0 has them.
var coreTables = []string{"users", "peers", "audit_log"}

// coreFirst sorts names, coreTables before the others.
func coreFirst(a, b string) int {
	rank := func(name string) int {
		if i := slices.Index(coreTables, name); i >= 0 {
			return i
		}
		return len(coreTables)
	}
	return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(a, b))
}

// oneLine is why something could not be read, for one line of text.
func oneLine(err error) string { return strings.Join(strings.Fields(driverMessage(err)), " ") }

// readManifest takes what a manifest says about the tables of its dump.
// listed is false for an older archive, which says nothing.
func readManifest(raw []byte) (m Manifest, listed bool) {
	if json.Unmarshal(raw, &m) != nil {
		return Manifest{}, false
	}
	return m, m.Tables != nil
}

// missingFrom is what an archive with this manifest lacks: what the backup
// could not read, and tables it lists that are not in the dump.
func (m Manifest) missingFrom(tables []string) []Missing {
	out := slices.Clone(m.Missing)
	for _, name := range m.Tables {
		if !slices.Contains(tables, name) {
			out = append(out, Missing{Table: name, Reason: "not in console/data.json"})
		}
	}
	return out
}

// DumpTables lists the tables of a dump: the members of its "tables". It
// reads r to the end in pieces, so a dump may be larger than the memory. It
// follows the brackets and strings only; a dump that was cut off is an
// error.
func DumpTables(r io.Reader) ([]string, error) {
	tables := []string{}
	var (
		text              []byte // the member's name that is read
		depth             int
		started           bool
		inString, escaped bool
		isName, inTables  bool // the string is a name; it is below "tables"
	)
	piece := make([]byte, 64<<10)
	for {
		n, err := r.Read(piece)
		for _, c := range piece[:n] {
			switch {
			case escaped:
				escaped = false
			case inString && c == '\\':
				escaped = true
			case inString && c == '"':
				inString = false
				if isName && depth == 1 {
					inTables = string(text) == "tables"
				} else if isName && depth == 2 && inTables {
					tables = append(tables, string(text))
				}
			case inString:
				if isName && depth <= 2 {
					text = append(text, c)
				}
			case c == '"':
				inString, text = true, text[:0]
			case c == '{' || c == '[':
				if started && depth == 0 {
					return nil, errors.New("console/data.json is damaged")
				}
				depth++
				started, isName = true, c == '{'
			case c == '}' || c == ']':
				depth--
			case c == ',':
				isName = true
			case c == ':':
				isName = false
			}
			if depth < 0 || !started && c > ' ' {
				return nil, errors.New("console/data.json is damaged")
			}
		}
		if err == io.EOF {
			if depth != 0 || !started {
				return nil, errors.New("console/data.json is cut off")
			}
			return tables, nil
		}
		if err != nil {
			return nil, err
		}
	}
}
