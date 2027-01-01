// Package addressbooks holds the address books the apps edit entry by
// entry: an account's own book and the shared books, which several
// accounts use with a rule each (read, read/write, full control). The
// server's client API (package api) serves them to the apps; the console's
// Address books page manages the shared ones.
//
// A book's data is JSON in the shape of an account's own address book,
// {"peers":[...],"tags":[...],"tag_colors":"{\"name\":color}"}, so the
// apps that still speak the whole-book API (GET and POST /api/ab) and the
// ones that edit entry by entry read and write the same own book.
package addressbooks

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/sets"
)

// Limits of a book's data.
const (
	// MaxBytes is the largest book, as for the whole-book API.
	MaxBytes = 512_000
	// MaxTagLen is the longest tag in characters.
	MaxTagLen = 50
	// MaxTags is the most tags on one entry.
	MaxTags = 20
	// MaxIDLen is the longest entry ID in characters.
	MaxIDLen = 64
	// MaxFieldLen is the longest other text field of an entry.
	MaxFieldLen = 4096
)

var (
	// ErrEntryExists is an entry added with an ID the book has.
	ErrEntryExists = errors.New("the address book has this ID already")
	// ErrNoEntry is an entry changed that the book does not have.
	ErrNoEntry = errors.New("the address book has no such ID")
	// ErrInvalidEntry is an entry without an ID, with a field of the
	// wrong type or too long.
	ErrInvalidEntry = errors.New("invalid address book entry")
	// ErrInvalidTag is a tag that is empty or too long.
	ErrInvalidTag = errors.New("invalid tag")
	// ErrTagExists is a tag added or renamed to a name the book has.
	ErrTagExists = errors.New("the address book has this tag already")
	// ErrNoTag is a tag changed that the book does not have.
	ErrNoTag = errors.New("the address book has no such tag")
	// ErrTooLarge is a book over MaxBytes.
	ErrTooLarge = errors.New("address book too large")
)

// entryText are the text fields an entry keeps, besides id, tags and the
// password fields; other fields an app sends are dropped.
var entryText = map[string]bool{
	"alias": true, "note": true, "hash": true, "username": true, "hostname": true,
	"platform": true, "forceAlwaysRelay": true, "rdpPort": true, "rdpUsername": true,
	"loginName": true, "device_group_name": true,
}

// SealedKey is the field of a shared book's entry that holds its
// password sealed by the server; nil in a change removes it.
const SealedKey = "password_sealed"

// Tag is a tag of a book with its colour, as the apps' ARGB number.
type Tag struct {
	Name  string `json:"name"`
	Color int64  `json:"color"`
}

// Doc is a book's data being read or changed.
type Doc struct {
	m map[string]any
}

// Parse reads a book's data; data that does not parse is an empty book.
func Parse(data string) *Doc {
	m := map[string]any{}
	if strings.TrimSpace(data) != "" {
		if err := json.Unmarshal([]byte(data), &m); err != nil || m == nil {
			m = map[string]any{}
		}
	}
	return &Doc{m: m}
}

// String is the data as JSON; ErrTooLarge when it is over MaxBytes.
func (d *Doc) String() (string, error) {
	out, err := json.Marshal(d.m)
	if err != nil {
		return "", err
	}
	if len(out) > MaxBytes {
		return "", ErrTooLarge
	}
	return string(out), nil
}

// Peers are the book's entries, each a copy that can be changed freely.
func (d *Doc) Peers() []map[string]any {
	raw, _ := d.m["peers"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		p, ok := item.(map[string]any)
		if !ok {
			continue
		}
		c := make(map[string]any, len(p))
		for k, v := range p {
			c[k] = v
		}
		out = append(out, c)
	}
	return out
}

func (d *Doc) setPeers(peers []map[string]any) {
	out := make([]any, len(peers))
	for i, p := range peers {
		out[i] = p
	}
	d.m["peers"] = out
}

// tagNames are the book's tags in order.
func (d *Doc) tagNames() []string {
	raw, _ := d.m["tags"].([]any)
	out := make([]string, 0, len(raw))
	for _, t := range raw {
		if s, ok := t.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (d *Doc) setTagNames(names []string) {
	out := make([]any, len(names))
	for i, n := range names {
		out[i] = n
	}
	d.m["tags"] = out
}

// colors reads tag_colors, which the apps keep as a JSON string.
func (d *Doc) colors() map[string]int64 {
	out := map[string]int64{}
	switch v := d.m["tag_colors"].(type) {
	case string:
		var m map[string]any
		if json.Unmarshal([]byte(v), &m) == nil {
			for k, c := range m {
				if n, ok := c.(float64); ok {
					out[k] = int64(n)
				}
			}
		}
	case map[string]any:
		for k, c := range v {
			if n, ok := c.(float64); ok {
				out[k] = int64(n)
			}
		}
	}
	return out
}

func (d *Doc) setColors(c map[string]int64) {
	b, _ := json.Marshal(c)
	d.m["tag_colors"] = string(b)
}

// Tags are the book's tags with their colours; a tag without a colour
// has 0.
func (d *Doc) Tags() []Tag {
	colors := d.colors()
	out := []Tag{}
	for _, n := range d.tagNames() {
		out = append(out, Tag{Name: n, Color: colors[n]})
	}
	return out
}

// PeerID is the trimmed ID of an entry, "" when it has none.
func PeerID(p map[string]any) string {
	id, _ := p["id"].(string)
	return strings.TrimSpace(id)
}

// clean checks an entry an app sent and keeps the fields a book stores:
// id, tags, the text fields and password. partial is an update, whose
// fields need only be the ones that change.
func clean(p map[string]any) (map[string]any, error) {
	id := PeerID(p)
	if id == "" || utf8.RuneCountInString(id) > MaxIDLen {
		return nil, ErrInvalidEntry
	}
	out := map[string]any{"id": id}
	for k, v := range p {
		switch {
		case k == "id":
		case k == "tags":
			tags, err := cleanTags(v)
			if err != nil {
				return nil, err
			}
			out["tags"] = tags
		case k == SealedKey:
			switch v.(type) {
			case nil, map[string]any:
				out[k] = v
			default:
				return nil, ErrInvalidEntry
			}
		case k == "same_server":
			if b, ok := v.(bool); ok {
				out[k] = b
			}
		case entryText[k] || k == "password":
			if v == nil {
				out[k] = ""
				continue
			}
			s, ok := v.(string)
			if !ok || utf8.RuneCountInString(s) > MaxFieldLen {
				return nil, ErrInvalidEntry
			}
			out[k] = s
		}
	}
	return out, nil
}

func cleanTags(v any) ([]any, error) {
	if v == nil {
		return []any{}, nil
	}
	raw, ok := v.([]any)
	if !ok {
		return nil, ErrInvalidEntry
	}
	seen := map[string]bool{}
	out := []any{}
	for _, t := range raw {
		s, ok := t.(string)
		if !ok {
			return nil, ErrInvalidEntry
		}
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		if utf8.RuneCountInString(s) > MaxTagLen {
			return nil, ErrInvalidTag
		}
		seen[s] = true
		out = append(out, s)
		if len(out) > MaxTags {
			return nil, ErrInvalidEntry
		}
	}
	return out, nil
}

// AddPeer adds an entry; ErrEntryExists when the book has its ID.
func (d *Doc) AddPeer(p map[string]any) error {
	entry, err := clean(p)
	if err != nil {
		return err
	}
	peers := d.Peers()
	for _, q := range peers {
		if PeerID(q) == entry["id"] {
			return ErrEntryExists
		}
	}
	for k, v := range entry {
		if v == nil {
			delete(entry, k)
		}
	}
	d.setPeers(append(peers, entry))
	return nil
}

// UpdatePeer sets the fields an app sent on the entry with its ID;
// ErrNoEntry when the book has none.
func (d *Doc) UpdatePeer(p map[string]any) error {
	change, err := clean(p)
	if err != nil {
		return err
	}
	peers := d.Peers()
	for i, q := range peers {
		if PeerID(q) != change["id"] {
			continue
		}
		for k, v := range change {
			if v == nil {
				delete(q, k)
			} else {
				q[k] = v
			}
		}
		peers[i] = q
		d.setPeers(peers)
		return nil
	}
	return ErrNoEntry
}

// DeletePeers removes the entries with the IDs; IDs the book lacks are
// skipped.
func (d *Doc) DeletePeers(ids []string) {
	drop := map[string]bool{}
	for _, id := range ids {
		drop[strings.TrimSpace(id)] = true
	}
	peers := d.Peers()
	kept := make([]map[string]any, 0, len(peers))
	for _, p := range peers {
		if !drop[PeerID(p)] {
			kept = append(kept, p)
		}
	}
	d.setPeers(kept)
}

func checkTag(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > MaxTagLen {
		return "", ErrInvalidTag
	}
	return name, nil
}

func (d *Doc) hasTag(name string) bool {
	for _, n := range d.tagNames() {
		if n == name {
			return true
		}
	}
	return false
}

// AddTag adds a tag with its colour; ErrTagExists when the book has it.
func (d *Doc) AddTag(name string, color int64) error {
	name, err := checkTag(name)
	if err != nil {
		return err
	}
	if d.hasTag(name) {
		return ErrTagExists
	}
	d.setTagNames(append(d.tagNames(), name))
	c := d.colors()
	c[name] = color
	d.setColors(c)
	return nil
}

// RenameTag renames a tag in the book and on every entry that has it.
func (d *Doc) RenameTag(oldName, newName string) error {
	newName, err := checkTag(newName)
	if err != nil {
		return err
	}
	if !d.hasTag(oldName) {
		return ErrNoTag
	}
	if oldName == newName {
		return nil
	}
	if d.hasTag(newName) {
		return ErrTagExists
	}
	names := d.tagNames()
	for i, n := range names {
		if n == oldName {
			names[i] = newName
		}
	}
	d.setTagNames(names)
	c := d.colors()
	if color, ok := c[oldName]; ok {
		delete(c, oldName)
		c[newName] = color
	}
	d.setColors(c)
	peers := d.Peers()
	for _, p := range peers {
		tags, _ := p["tags"].([]any)
		for i, t := range tags {
			if t == oldName {
				tags[i] = newName
			}
		}
	}
	d.setPeers(peers)
	return nil
}

// SetTagColor changes the colour of a tag; ErrNoTag when the book lacks
// it.
func (d *Doc) SetTagColor(name string, color int64) error {
	if !d.hasTag(name) {
		return ErrNoTag
	}
	c := d.colors()
	c[name] = color
	d.setColors(c)
	return nil
}

// DeleteTags removes the tags from the book and from every entry.
func (d *Doc) DeleteTags(names []string) {
	drop := sets.Of(names...)
	kept := []string{}
	for _, n := range d.tagNames() {
		if !drop[n] {
			kept = append(kept, n)
		}
	}
	d.setTagNames(kept)
	c := d.colors()
	for n := range drop {
		delete(c, n)
	}
	d.setColors(c)
	peers := d.Peers()
	for _, p := range peers {
		tags, ok := p["tags"].([]any)
		if !ok {
			continue
		}
		out := []any{}
		for _, t := range tags {
			if s, _ := t.(string); !drop[s] {
				out = append(out, t)
			}
		}
		p["tags"] = out
	}
	d.setPeers(peers)
}
