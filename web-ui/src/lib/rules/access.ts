/** Who may open Policies and Device identity: the server's admin role check is the reference (console/access/nav.go) */

export const ADMIN_ROLES: ReadonlySet<string> = new Set([
	'super_admin',
	'admin',
	'global_admin',
	'server_admin'
]);

export function isAdminRole(role: string | null | undefined): boolean {
	return ADMIN_ROLES.has(role ?? '');
}
