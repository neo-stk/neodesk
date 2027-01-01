package backup

import "github.com/neodeskapp/neodesk/neodesk-server/console/branding"

// oldArchiveNames are the members a manifest, goserver/data.json and a
// settings snapshot of format version 1 (before NeoDesk 4.0.0) named in
// camelCase, by old name. The rows of the tables keep what they held; the
// start-up migration renames what the database stores, and a restore runs
// it again (migrateRestored).
var oldArchiveNames = map[string]string{
	"addressBooks": "address_books",
	"auditEvents":  "audit_events",
	"dbType":       "db_type",
	"deviceGroups": "device_groups",
	"goServer":     "go_server",
	"serverHealth": "server_health",
	"userGroups":   "user_groups",
}

// withNewArchiveNames is a manifest or a snapshot of version 1 with the
// names of version 2: the members of oldArchiveNames are renamed in the
// object itself and in its "console" part, which hold them, and the
// branding settings get their 4.0.0 names (SaveBranding ignores others).
// Settings and rows are left as they are: the migration renames them once
// they are stored.
func withNewArchiveNames(v any) any {
	o, ok := v.(*branding.Object)
	if !ok {
		return v
	}
	out := renamedMembers(o)
	if console, ok := branding.Field(out, "console").(*branding.Object); ok {
		console = renamedMembers(console)
		if brand, has := console.Get("branding"); has {
			console.Set("branding", branding.WithNewNames(brand))
		}
		out.Set("console", console)
	}
	return out
}

// renamedMembers is o with the members of oldArchiveNames renamed, in
// order. A member whose new name is there too is dropped.
func renamedMembers(o *branding.Object) *branding.Object {
	out := branding.NewObject()
	for _, key := range o.Keys() {
		name, old := oldArchiveNames[key]
		if old && o.Has(name) {
			continue
		}
		if !old {
			name = key
		}
		value, _ := o.Get(key)
		out.Set(name, value)
	}
	return out
}
