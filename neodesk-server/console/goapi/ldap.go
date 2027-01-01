package goapi

import (
	"context"
	"net/http"
)

// Directory (LDAP) settings.

// GetLDAPConfig calls GET /api/auth/ldap/config. W or F1; the bind password
// is masked.
func (c *Client) GetLDAPConfig(ctx context.Context) *Object {
	return c.wrapped(ctx, f1, http.MethodGet, "/auth/ldap/config")
}
