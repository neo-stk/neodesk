package tenant

import "github.com/neo-stk/neodesk/neodesk-server/auth"

// PermOrgView lets a member see the organization it belongs to. Every
// membership holds it.
const PermOrgView = "org.view"

// platformOperations act on the installation rather than one organization.
// A tenant role never holds them; a principal gets one only through an
// explicit platform grant.
var platformOperations = map[string]bool{
	auth.PermServerConfig:      true,
	auth.PermServerKeys:        true,
	auth.PermServerAttestation: true,
	auth.PermOrgCreate:         true,
	auth.PermOrgDelete:         true,
	auth.PermMetricsView:       true,
	auth.PermBlocklistEdit:     true,
	auth.PermAuditVerify:       true,
	auth.PermUserImpersonate:   true,
	auth.PermBrandingEdit:      true,
}

// IsPlatformOperation reports whether a permission acts on the whole
// installation.
func IsPlatformOperation(permission string) bool {
	return platformOperations[permission]
}
