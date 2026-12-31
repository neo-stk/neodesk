/**
 * Roles and permission overrides (routes/permissions.routes.js, a proxy to
 * the Go server's /api/roles and /api/role-permissions). Reading roles needs
 * user.view, reading overrides server.config; changing them needs a super
 * admin (commit 024540ff). Custom roles (console/routes/permissions/custom.go)
 * are made, renamed and deleted here too, by super admins.
 */

import * as v from 'valibot';
import { setCustomRoles } from '#lib/state/custom-roles.svelte.ts';
import { api, ApiError, Ok, wrapped } from './client.ts';
import { List } from './lists.ts';

const Strings = List(v.string());

export const RoleInfo = v.looseObject({
	name: v.string(),
	level: v.pipe(
		v.optional(v.nullable(v.number()), 0),
		v.transform((n) => n ?? 0)
	),
	is_super_admin: v.pipe(
		v.optional(v.nullable(v.boolean()), false),
		v.transform((b) => !!b)
	),
	is_server_level: v.pipe(
		v.optional(v.nullable(v.boolean()), false),
		v.transform((b) => !!b)
	),
	/** The role's defaults; what a custom role has, since it has no defaults */
	permissions: Strings,
	/** Permissions the code fixes for the role, each with the rule's name: a tick there has no effect */
	fixed: v.pipe(
		v.optional(v.nullable(v.record(v.string(), v.string())), null),
		v.transform((f) => f ?? {})
	),
	/** A role a super admin made: its label and description are what the console shows */
	custom: v.pipe(
		v.optional(v.nullable(v.boolean()), false),
		v.transform((b) => !!b)
	),
	label: v.pipe(
		v.optional(v.nullable(v.string()), ''),
		v.transform((s) => s ?? '')
	),
	description: v.pipe(
		v.optional(v.nullable(v.string()), ''),
		v.transform((s) => s ?? '')
	)
});
export type RoleInfo = v.InferOutput<typeof RoleInfo>;

/** A permission another one needs to be of any use; reason is a key ("devices_page") */
export const PermissionNeed = v.looseObject({ permission: v.string(), reason: v.string() });
export type PermissionNeed = v.InferOutput<typeof PermissionNeed>;

/** For each permission the ones it needs; a permission that needs none is missing */
const Requires = v.pipe(
	v.optional(v.nullable(v.record(v.string(), v.array(PermissionNeed))), null),
	v.transform((r) => r ?? {})
);

export async function listRoles(
	signal?: AbortSignal
): Promise<{ roles: RoleInfo[]; all: string[]; requires: Record<string, PermissionNeed[]> }> {
	const out = await api(
		wrapped(
			v.looseObject({
				roles: List(RoleInfo),
				all_permissions: Strings,
				requires: Requires
			})
		),
		'/api/panel/roles',
		{ signal }
	);
	const roles = out.roles;
	// Every role list of the console names custom roles by label
	setCustomRoles(roles);
	return { roles, all: out.all_permissions, requires: out.requires };
}

/** What the role has now: defaults with the overrides applied */
export async function roleEffective(role: string, signal?: AbortSignal): Promise<string[]> {
	const out = await api(
		wrapped(v.looseObject({ permissions: Strings })),
		`/api/panel/roles/${encodeURIComponent(role)}/permissions`,
		{ signal }
	);
	return out.permissions;
}

export const RoleOverride = v.looseObject({
	role: v.string(),
	permission: v.string(),
	granted: v.pipe(
		v.union([v.boolean(), v.number()]),
		v.transform((b) => b === true || b === 1)
	)
});
export type RoleOverride = v.InferOutput<typeof RoleOverride>;

/** Needs server.config */
export async function listOverrides(signal?: AbortSignal): Promise<RoleOverride[]> {
	const out = await api(
		wrapped(v.looseObject({ overrides: List(RoleOverride) })),
		'/api/panel/role-permissions',
		{ signal }
	);
	return out.overrides;
}

/** One change of a batch: allow (true), deny (false) or back to the role's default (null) */
export interface RoleChange {
	permission: string;
	granted: boolean | null;
}

const RoleChangeSchema = v.looseObject({ permission: v.string(), granted: v.nullable(v.boolean()) });

const BatchAnswer = v.looseObject({
	previous: v.array(RoleChangeSchema),
	permissions: Strings
});

/**
 * Change several permissions of a role at once. The server checks every
 * change before it writes one and writes one audit entry. previous holds
 * what was stored before each change: sending it back undoes the batch.
 * permissions are the role's permissions after. Needs a super admin
 */
export async function saveRoleChanges(
	role: string,
	changes: RoleChange[]
): Promise<{ previous: RoleChange[]; permissions: string[] }> {
	return api(wrapped(BatchAnswer), '/api/panel/role-permissions/batch', {
		method: 'POST',
		body: { role, changes }
	});
}

/* ── Custom roles ── */

/** A custom role as the role routes answer it */
const CustomRoleAnswer = v.looseObject({
	name: v.string(),
	label: v.string(),
	description: v.pipe(
		v.optional(v.nullable(v.string()), ''),
		v.transform((s) => s ?? '')
	),
	permissions: Strings,
	signed_out: v.pipe(
		v.optional(v.nullable(v.number()), 0),
		v.transform((n) => n ?? 0)
	)
});
export type CustomRoleAnswer = v.InferOutput<typeof CustomRoleAnswer>;

/** What still names a custom role; settings are "ldap", "oidc", "saml" (with SCIM) and "passkeys" */
export const RoleUses = v.looseObject({
	accounts: v.pipe(
		v.optional(v.nullable(v.number()), 0),
		v.transform((n) => n ?? 0)
	),
	api_keys: v.pipe(
		v.optional(v.nullable(v.number()), 0),
		v.transform((n) => n ?? 0)
	),
	settings: Strings,
	in_use: v.pipe(
		v.optional(v.nullable(v.boolean()), false),
		v.transform((b) => !!b)
	)
});
export type RoleUses = v.InferOutput<typeof RoleUses>;

/**
 * Make a custom role: with the permissions given, or with what copyFrom
 * (any role) has now. The server answers 409 role_label_taken or
 * role_limit, and 403 permission_not_held. Needs a super admin
 */
export function createRole(body: {
	label: string;
	description?: string;
	permissions?: string[];
	copyFrom?: string;
}): Promise<CustomRoleAnswer> {
	const { copyFrom, ...rest } = body;
	return api(wrapped(CustomRoleAnswer), '/api/panel/roles', {
		method: 'POST',
		body: copyFrom ? { label: rest.label, description: rest.description, copy_from: copyFrom } : rest
	});
}

/** Rename a custom role or change its description; signed_out counts the accounts signed out. Needs a super admin */
export function updateRole(
	name: string,
	body: { label?: string; description?: string; permissions?: string[] }
): Promise<CustomRoleAnswer> {
	return api(wrapped(CustomRoleAnswer), `/api/panel/roles/${encodeURIComponent(name)}`, {
		method: 'PATCH',
		body
	});
}

/** Delete a custom role. One still in use answers 409 role_in_use (roleInUse reads what uses it). Needs a super admin */
export function deleteRole(name: string) {
	return api(Ok, `/api/panel/roles/${encodeURIComponent(name)}`, { method: 'DELETE' });
}

/** What still names a custom role. Needs a super admin */
export function roleUses(name: string, signal?: AbortSignal): Promise<RoleUses> {
	return api(wrapped(RoleUses), `/api/panel/roles/${encodeURIComponent(name)}/uses`, { signal });
}

/** What uses the role, when a delete was refused because the role is in use; null for any other error */
export function roleInUse(err: unknown): RoleUses | null {
	if (!(err instanceof ApiError) || err.code !== 'role_in_use') return null;
	const uses = (err.data as { uses?: unknown } | null)?.uses;
	const parsed = v.safeParse(RoleUses, uses ?? {});
	return parsed.success ? parsed.output : null;
}
