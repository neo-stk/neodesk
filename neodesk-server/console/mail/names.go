package mail

import (
	"context"
	"slices"

	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// tlsVerifyMember is the member of the SMTP settings that turns the check
// of the mail server's certificate on or off; before 4.0.0 it was named
// tlsVerify (docs/api-renames-4.0.0.md).
const tlsVerifyMember = "tls_verify"

// EnsureNames converts a stored SMTP configuration written before 4.0.0:
// its member tlsVerify takes the name tls_verify, in its place and with
// its value. It runs at every start and writes only a row that still has
// the old name; a row with both keeps the new one's value.
func EnsureNames(ctx context.Context, db *store.DB) error {
	text, ok, err := getSetting(ctx, db, settingKey)
	if err != nil || !ok || text == "" {
		return err
	}
	doc, err := parseJSON(text)
	if err != nil || doc.Kind() != jsjson.Object {
		return nil
	}
	keys := doc.Keys()
	if !slices.Contains(keys, "tlsVerify") {
		return nil
	}
	var out jsjson.Value
	for _, key := range keys {
		member := doc.Get(key)
		if key == "tlsVerify" {
			if slices.Contains(keys, tlsVerifyMember) {
				continue
			}
			key = tlsVerifyMember
		}
		out = out.With(key, member)
	}
	return store.SetSetting(ctx, db, settingKey, stringify(out))
}
