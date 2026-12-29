// Package scim is SCIM 2.0 provisioning (RFC 7643, 7644) for the
// console's single sign-on accounts: an identity provider such as Entra
// ID or Okta makes, changes, deactivates and deletes accounts and their
// user groups at /scim/v2, with an API token of the scope "scim".
//
// SCIM sees the single sign-on accounts only (provider saml, oidc or
// scim); an account it makes has the provider "scim", which SAML and OIDC
// sign in as their own. Password and directory accounts are never listed,
// changed or taken over: a userName of one is a uniqueness conflict.
// Groups are the console's user groups that SCIM made (scim_groups);
// their members are SCIM-visible accounts.
//
// The routes are in console/routes/scim; this package has the resources,
// the filter and PATCH grammar the providers send, and the store.
package scim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The schema URNs.
const (
	SchemaUser         = "urn:ietf:params:scim:schemas:core:2.0:User"
	SchemaGroup        = "urn:ietf:params:scim:schemas:core:2.0:Group"
	SchemaListResponse = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	SchemaPatchOp      = "urn:ietf:params:scim:api:messages:2.0:PatchOp"
	SchemaError        = "urn:ietf:params:scim:api:messages:2.0:Error"
	SchemaSPConfig     = "urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"
	SchemaResourceType = "urn:ietf:params:scim:schemas:core:2.0:ResourceType"
	SchemaSchema       = "urn:ietf:params:scim:schemas:core:2.0:Schema"
	// SchemaEnterprise is Entra ID's and Okta's enterprise extension; its
	// attributes are taken and ignored.
	SchemaEnterprise = "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"
)

// MaxResults is the most resources a list answers.
const MaxResults = 200

// ssoProviders are the account providers SCIM sees.
var ssoProviders = []string{"saml", "oidc", "scim"}

// Error is a SCIM error answer.
type Error struct {
	Status   int
	ScimType string
	Detail   string
}

func (e *Error) Error() string { return e.Detail }

func bad(scimType, format string, args ...any) *Error {
	return &Error{Status: 400, ScimType: scimType, Detail: fmt.Sprintf(format, args...)}
}

// ErrNotFound is a resource that is not there, or not SCIM's.
var ErrNotFound = &Error{Status: 404, Detail: "Resource not found"}

// Ensure makes the tables: the external id SCIM keeps for an account and
// the user groups SCIM made, with theirs.
func Ensure(ctx context.Context, db *store.DB) error {
	for _, q := range []string{
		db.Pick(`CREATE TABLE IF NOT EXISTS scim_users (
			user_id INTEGER PRIMARY KEY,
			external_id TEXT NOT NULL DEFAULT '',
			created_ms INTEGER NOT NULL,
			updated_ms INTEGER NOT NULL
		)`, `CREATE TABLE IF NOT EXISTS scim_users (
			user_id BIGINT PRIMARY KEY,
			external_id TEXT NOT NULL DEFAULT '',
			created_ms BIGINT NOT NULL,
			updated_ms BIGINT NOT NULL
		)`),
		db.Pick(`CREATE TABLE IF NOT EXISTS scim_groups (
			group_id INTEGER PRIMARY KEY,
			external_id TEXT NOT NULL DEFAULT '',
			created_ms INTEGER NOT NULL,
			updated_ms INTEGER NOT NULL
		)`, `CREATE TABLE IF NOT EXISTS scim_groups (
			group_id BIGINT PRIMARY KEY,
			external_id TEXT NOT NULL DEFAULT '',
			created_ms BIGINT NOT NULL,
			updated_ms BIGINT NOT NULL
		)`),
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			return fmt.Errorf("scim tables: %w", err)
		}
	}
	return nil
}

// User is an account as SCIM shows it.
type User struct {
	ID          int64
	UserName    string
	ExternalID  string
	DisplayName string
	Email       string
	Active      bool
	Groups      []Ref
	Created     time.Time
	Modified    time.Time
}

// Group is a user group as SCIM shows it.
type Group struct {
	ID          int64
	DisplayName string
	ExternalID  string
	Members     []Ref
	Created     time.Time
	Modified    time.Time
}

// Ref is a member of a group, or a group of a user.
type Ref struct {
	ID      int64
	Display string
}

// --- JSON -----------------------------------------------------------------

type meta struct {
	ResourceType string `json:"resourceType"`
	Created      string `json:"created,omitempty"`
	LastModified string `json:"lastModified,omitempty"`
	Location     string `json:"location"`
}

type refJSON struct {
	Value   string `json:"value"`
	Ref     string `json:"$ref,omitempty"`
	Display string `json:"display,omitempty"`
}

type emailJSON struct {
	Value   string `json:"value"`
	Type    string `json:"type,omitempty"`
	Primary bool   `json:"primary"`
}

type nameJSON struct {
	Formatted string `json:"formatted,omitempty"`
}

// UserJSON is a user resource.
type UserJSON struct {
	Schemas     []string    `json:"schemas"`
	ID          string      `json:"id"`
	ExternalID  string      `json:"externalId,omitempty"`
	UserName    string      `json:"userName"`
	Name        *nameJSON   `json:"name,omitempty"`
	DisplayName string      `json:"displayName,omitempty"`
	Emails      []emailJSON `json:"emails,omitempty"`
	Active      bool        `json:"active"`
	Groups      []refJSON   `json:"groups"`
	Meta        meta        `json:"meta"`
}

// GroupJSON is a group resource.
type GroupJSON struct {
	Schemas     []string `json:"schemas"`
	ID          string   `json:"id"`
	ExternalID  string   `json:"externalId,omitempty"`
	DisplayName string   `json:"displayName"`
	// Members is nil for excludedAttributes=members, else a list, empty
	// for none.
	Members *[]refJSON `json:"members,omitempty"`
	Meta    meta       `json:"meta"`
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return httpx.ISOTime(t)
}

// JSON is the user as a resource; base is the address of /scim/v2.
func (u *User) JSON(base string) UserJSON {
	out := UserJSON{Schemas: []string{SchemaUser}, ID: strconv.FormatInt(u.ID, 10), ExternalID: u.ExternalID,
		UserName: u.UserName, DisplayName: u.DisplayName, Active: u.Active, Groups: []refJSON{},
		Meta: meta{ResourceType: "User", Created: stamp(u.Created), LastModified: stamp(u.Modified), Location: base + "/Users/" + strconv.FormatInt(u.ID, 10)}}
	if u.DisplayName != "" {
		out.Name = &nameJSON{Formatted: u.DisplayName}
	}
	if u.Email != "" {
		out.Emails = []emailJSON{{Value: u.Email, Type: "work", Primary: true}}
	}
	for _, g := range u.Groups {
		id := strconv.FormatInt(g.ID, 10)
		out.Groups = append(out.Groups, refJSON{Value: id, Ref: base + "/Groups/" + id, Display: g.Display})
	}
	return out
}

// JSON is the group as a resource; members is false for
// excludedAttributes=members.
func (g *Group) JSON(base string, members bool) GroupJSON {
	id := strconv.FormatInt(g.ID, 10)
	out := GroupJSON{Schemas: []string{SchemaGroup}, ID: id, ExternalID: g.ExternalID, DisplayName: g.DisplayName,
		Meta: meta{ResourceType: "Group", Created: stamp(g.Created), LastModified: stamp(g.Modified), Location: base + "/Groups/" + id}}
	if members {
		list := []refJSON{}
		for _, m := range g.Members {
			mid := strconv.FormatInt(m.ID, 10)
			list = append(list, refJSON{Value: mid, Ref: base + "/Users/" + mid, Display: m.Display})
		}
		out.Members = &list
	}
	return out
}

// --- what a request sets ---------------------------------------------------

// UserChange is what a POST, PUT or PATCH sets on a user; nil leaves a
// field as it is.
type UserChange struct {
	UserName    *string
	ExternalID  *string
	DisplayName *string
	Email       *string
	Active      *bool

	// The parts of a name given one by one (name.givenName,
	// name.familyName)
	given, family *string
}

// joinName makes the name from its parts when both are given and nothing
// else names the account.
func (c *UserChange) joinName() {
	if c.given == nil || c.family == nil || c.DisplayName != nil && *c.DisplayName != "" {
		return
	}
	name := strings.TrimSpace(*c.given + " " + *c.family)
	c.DisplayName = &name
}

// GroupChange is what a request sets on a group. Members nil leaves them;
// Add and Remove change them by id.
type GroupChange struct {
	DisplayName *string
	ExternalID  *string
	Members     []int64
	SetMembers  bool
	Add         []int64
	Remove      []int64
}

// boolOf reads a SCIM boolean: Entra ID sends "True" and "False" as text.
func boolOf(v any) (bool, bool) {
	switch b := v.(type) {
	case bool:
		return b, true
	case string:
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	return false, false
}

func textOf(v any) (string, bool) {
	s, ok := v.(string)
	return strings.TrimSpace(s), ok
}

// emailOf takes the primary (else the first work, else the first) address
// of an emails list.
func emailOf(v any) (string, bool) {
	list, ok := v.([]any)
	if !ok {
		return "", false
	}
	first, work := "", ""
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		value, _ := textOf(m["value"])
		primary, _ := boolOf(m["primary"])
		typ, _ := textOf(m["type"])
		if primary {
			return value, true
		}
		if first == "" {
			first = value
		}
		if work == "" && strings.EqualFold(typ, "work") {
			work = value
		}
	}
	if work != "" {
		return work, true
	}
	return first, true
}

// nameOf takes name.formatted, else givenName and familyName.
func nameOf(v any) (string, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	if f, _ := textOf(m["formatted"]); f != "" {
		return f, true
	}
	given, _ := textOf(m["givenName"])
	family, _ := textOf(m["familyName"])
	return strings.TrimSpace(given + " " + family), true
}

// UserFromJSON reads a user resource of a POST or PUT.
func UserFromJSON(body map[string]any) (UserChange, error) {
	var c UserChange
	for key, v := range body {
		if err := setUserAttr(&c, key, "", v); err != nil {
			return c, err
		}
	}
	if c.UserName == nil || *c.UserName == "" {
		return c, bad("invalidValue", "userName is required")
	}
	return c, nil
}

// setUserAttr sets one attribute by its name (any case, as SCIM names are
// case-insensitive) and a sub-attribute path of it.
func setUserAttr(c *UserChange, key, sub string, v any) error {
	switch strings.ToLower(key) {
	case "username":
		s, ok := textOf(v)
		if !ok {
			return bad("invalidValue", "userName must be text")
		}
		c.UserName = &s
	case "externalid":
		s, _ := textOf(v)
		c.ExternalID = &s
	case "displayname":
		s, _ := textOf(v)
		if c.DisplayName == nil || s != "" {
			c.DisplayName = &s
		}
	case "name":
		s, _ := textOf(v)
		switch strings.ToLower(sub) {
		case "":
			if s, ok := nameOf(v); ok && s != "" && (c.DisplayName == nil || *c.DisplayName == "") {
				c.DisplayName = &s
			}
		case "formatted":
			c.DisplayName = &s
		case "givenname":
			c.given = &s
		case "familyname":
			c.family = &s
		}
	case "emails":
		if sub != "" {
			s, _ := textOf(v)
			c.Email = &s
		} else if s, ok := emailOf(v); ok {
			c.Email = &s
		}
	case "active":
		b, ok := boolOf(v)
		if !ok {
			return bad("invalidValue", "active must be true or false")
		}
		c.Active = &b
	}
	// Everything else (schemas, id, meta, the enterprise extension,
	// phone numbers, roles, password) is taken and ignored
	return nil
}

// --- PATCH ---------------------------------------------------------------

// Op is one operation of a PATCH.
type Op struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value"`
}

// Patch is a PATCH request body.
type Patch struct {
	Schemas    []string `json:"schemas"`
	Operations []Op     `json:"Operations"`
}

// ParsePatch reads a PATCH body.
func ParsePatch(raw []byte) (*Patch, error) {
	var p Patch
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, bad("invalidSyntax", "The body is not a PatchOp")
	}
	if len(p.Operations) == 0 {
		return nil, bad("invalidSyntax", "Operations is empty")
	}
	for i := range p.Operations {
		p.Operations[i].Op = strings.ToLower(strings.TrimSpace(p.Operations[i].Op))
		switch p.Operations[i].Op {
		case "add", "replace", "remove":
		default:
			return nil, bad("invalidSyntax", "Unknown op %q", p.Operations[i].Op)
		}
	}
	return &p, nil
}

// attrPath splits a PATCH path: emails[type eq "work"].value gives emails
// and value; name.formatted gives name and formatted.
var attrPath = regexp.MustCompile(`^([A-Za-z:.0-9]*?:)?([A-Za-z]+)(\[[^\]]*\])?(?:\.([A-Za-z]+))?$`)

// workEmail is a filter that means the address the account keeps.
var workEmail = regexp.MustCompile(`(?i)\btype\s+eq\s+"work"|\bprimary\s+eq\s+"?true\b`)

// otherEmail reports whether a path names something else than the work or
// primary address: another address (emails[type eq "home"].value) or
// another part of one (emails[type eq "work"].type). The account keeps one
// address, so such a change is taken and ignored.
func otherEmail(key, filter, sub string) bool {
	return strings.EqualFold(key, "emails") &&
		(filter != "" && !workEmail.MatchString(filter) || sub != "" && !strings.EqualFold(sub, "value"))
}

// otherEmails reports whether every entry of an emails list names another
// type than work and none is the primary address.
func otherEmails(v any) bool {
	list, _ := v.([]any)
	for _, item := range list {
		m, _ := item.(map[string]any)
		typ, _ := textOf(m["type"])
		if primary, _ := boolOf(m["primary"]); primary || typ == "" || strings.EqualFold(typ, "work") {
			return false
		}
	}
	return len(list) > 0
}

// addsOtherEmail reports whether an operation adds only other addresses to an
// account's (otherEmails): the account keeps its own one.
func addsOtherEmail(op, key, filter string, v any) bool {
	return op == "add" && filter == "" && strings.EqualFold(key, "emails") && otherEmails(v)
}

// UserPatch turns a PATCH into a user change.
func UserPatch(p *Patch) (UserChange, error) {
	var c UserChange
	for _, op := range p.Operations {
		if op.Path == "" {
			// No path: the value is an object of attributes (Okta)
			m, ok := op.Value.(map[string]any)
			if !ok {
				return c, bad("invalidValue", "An operation without a path needs an object value")
			}
			if op.Op == "remove" {
				return c, bad("noTarget", "remove needs a path")
			}
			for key, v := range m {
				// A key can be a path too: "name.givenName" (Entra ID)
				sub := ""
				if parts := attrPath.FindStringSubmatch(key); parts != nil {
					key, sub = parts[2], parts[4]
					if otherEmail(key, parts[3], sub) || addsOtherEmail(op.Op, key, parts[3], v) {
						continue
					}
				}
				if strings.EqualFold(sub, "formatted") {
					// As in the name object, so a display name beside it counts first
					sub, v = "", map[string]any{"formatted": v}
				}
				if err := setUserAttr(&c, key, sub, v); err != nil {
					return c, err
				}
			}
			continue
		}
		parts := attrPath.FindStringSubmatch(strings.TrimSpace(op.Path))
		if parts == nil {
			return c, bad("invalidPath", "The path %q is not understood", op.Path)
		}
		key, sub := parts[2], parts[4]
		if otherEmail(key, parts[3], sub) || addsOtherEmail(op.Op, key, parts[3], op.Value) {
			continue
		}
		if op.Op == "remove" {
			// Only what can be emptied: the address, the name, the id
			empty := ""
			switch strings.ToLower(key) {
			case "emails":
				if !otherEmails(op.Value) {
					c.Email = &empty
				}
			case "displayname":
				c.DisplayName = &empty
			case "name":
				switch strings.ToLower(sub) {
				case "", "formatted":
					c.DisplayName = &empty
				default:
					_ = setUserAttr(&c, key, sub, "")
				}
			case "externalid":
				c.ExternalID = &empty
			}
			continue
		}
		if err := setUserAttr(&c, key, sub, op.Value); err != nil {
			return c, err
		}
	}
	c.joinName()
	return c, nil
}

// memberIDs reads a members value: [{"value": "12"}, ...].
func memberIDs(v any) ([]int64, error) {
	list, ok := v.([]any)
	if !ok {
		if v == nil {
			return nil, nil
		}
		return nil, bad("invalidValue", "members must be a list")
	}
	var out []int64
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, bad("invalidValue", "a member must be an object with value")
		}
		s, _ := textOf(m["value"])
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, bad("invalidValue", "member %q is not a user id", s)
		}
		out = append(out, id)
	}
	return out, nil
}

// memberFilter is members[value eq "12"].
var memberFilter = regexp.MustCompile(`(?i)^members\[\s*value\s+eq\s+"([0-9]+)"\s*\]$`)

// GroupFromJSON reads a group resource of a POST or PUT.
func GroupFromJSON(body map[string]any) (GroupChange, error) {
	var c GroupChange
	for key, v := range body {
		switch strings.ToLower(key) {
		case "displayname":
			s, _ := textOf(v)
			c.DisplayName = &s
		case "externalid":
			s, _ := textOf(v)
			c.ExternalID = &s
		case "members":
			ids, err := memberIDs(v)
			if err != nil {
				return c, err
			}
			c.Members, c.SetMembers = ids, true
		}
	}
	if c.DisplayName == nil || *c.DisplayName == "" {
		return c, bad("invalidValue", "displayName is required")
	}
	return c, nil
}

// GroupPatch turns a PATCH into a group change.
func GroupPatch(p *Patch) (GroupChange, error) {
	var c GroupChange
	for _, op := range p.Operations {
		path := strings.TrimSpace(op.Path)
		if m := memberFilter.FindStringSubmatch(path); m != nil {
			id, _ := strconv.ParseInt(m[1], 10, 64)
			if op.Op != "remove" {
				return c, bad("invalidPath", "Only remove takes a member filter")
			}
			c.Remove = append(c.Remove, id)
			continue
		}
		switch strings.ToLower(path) {
		case "":
			m, ok := op.Value.(map[string]any)
			if !ok {
				return c, bad("invalidValue", "An operation without a path needs an object value")
			}
			for key, v := range m {
				switch strings.ToLower(key) {
				case "displayname":
					s, _ := textOf(v)
					c.DisplayName = &s
				case "externalid":
					s, _ := textOf(v)
					c.ExternalID = &s
				case "members":
					ids, err := memberIDs(v)
					if err != nil {
						return c, err
					}
					if op.Op == "add" {
						c.Add = append(c.Add, ids...)
					} else {
						c.Members, c.SetMembers = ids, true
					}
				}
			}
		case "displayname":
			s, _ := textOf(op.Value)
			c.DisplayName = &s
		case "externalid":
			s, _ := textOf(op.Value)
			c.ExternalID = &s
		case "members":
			ids, err := memberIDs(op.Value)
			if err != nil {
				return c, err
			}
			switch op.Op {
			case "add":
				c.Add = append(c.Add, ids...)
			case "remove":
				if op.Value == nil {
					c.Members, c.SetMembers = []int64{}, true
				} else {
					c.Remove = append(c.Remove, ids...)
				}
			default:
				c.Members, c.SetMembers = ids, true
			}
		default:
			return c, bad("invalidPath", "The path %q is not understood", op.Path)
		}
	}
	return c, nil
}

// --- filters ---------------------------------------------------------------

// Filter is the one form of filter the providers send: an attribute, eq,
// and a quoted value.
type Filter struct {
	Attr  string
	Value string
}

var filterRE = regexp.MustCompile(`(?i)^\s*([A-Za-z.]+(?:\[[^\]]*\])?(?:\.[A-Za-z]+)?)\s+eq\s+"((?:[^"\\]|\\.)*)"\s*$`)

// ParseFilter reads a filter; "" is none. Attributes are compared in
// lower case: username, externalid, id, displayname, emails.value.
func ParseFilter(raw string) (*Filter, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	m := filterRE.FindStringSubmatch(raw)
	if m == nil {
		return nil, bad("invalidFilter", "Only filters of the form attribute eq \"value\" are supported")
	}
	value := strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(m[2])
	attr := strings.ToLower(m[1])
	if strings.HasPrefix(attr, "emails") {
		attr = "emails.value"
	}
	switch attr {
	case "username", "externalid", "id", "displayname", "emails.value":
	default:
		return nil, bad("invalidFilter", "Filtering on %s is not supported", m[1])
	}
	return &Filter{Attr: attr, Value: value}, nil
}

// --- errors ----------------------------------------------------------------

// AsError turns err into a SCIM error: its own, or a 500.
func AsError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Status: 500, Detail: "The server could not do this"}
}
