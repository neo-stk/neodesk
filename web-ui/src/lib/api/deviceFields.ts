/**
 * Device fields: the fields admins define under Settings › Device fields
 * (customer, contract, warranty date) and each device's values. The routes
 * are in neodesk-server/console/routes/devicefields; the rules of the
 * values (types, limits, what an account sees) in
 * neodesk-server/console/devicefields.
 */

import * as v from 'valibot';
import { api, TimeMsOr0, wrapped } from './client.ts';
import { List } from './lists.ts';
import type { FieldBody, FieldType } from '#lib/devicefields/model.ts';

export type { FieldBody };

const Type = v.picklist([
	'text',
	'longtext',
	'number',
	'date',
	'yesno',
	'link',
	'choice'
] satisfies FieldType[]);

/** A value as JSON gives it: text, a number, yes or no, labels of a choice field with several values */
const Value = v.nullable(v.union([v.string(), v.number(), v.boolean(), v.array(v.string())]));
export type FieldValue = v.InferOutput<typeof Value>;

const Choice = v.object({ id: v.number(), label: v.string() });
export type Choice = v.InferOutput<typeof Choice>;

const FieldDef = v.object({
	id: v.number(),
	org_id: v.optional(v.string(), ''),
	key: v.string(),
	label: v.string(),
	type: Type,
	help: v.optional(v.string(), ''),
	default: v.optional(Value, null),
	required: v.optional(v.boolean(), false),
	restricted: v.optional(v.boolean(), false),
	personal: v.optional(v.boolean(), false),
	multiple: v.optional(v.boolean(), false),
	choices: v.optional(v.nullable(v.array(Choice)), []),
	position: v.optional(v.number(), 0),
	kept_by: v.optional(v.string(), ''),
	can_manage: v.optional(v.boolean(), false),
	value_count: v.optional(v.number())
});
export type FieldDef = Omit<v.InferOutput<typeof FieldDef>, 'choices'> & { choices: Choice[] };

const Limits = v.object({
	fields: v.number(),
	key: v.number(),
	label: v.number(),
	help: v.number(),
	text: v.number(),
	value: v.number(),
	choices: v.number()
});
export type Limits = v.InferOutput<typeof Limits>;

/** The limits of the server (console/devicefields/types.go), for a list that has not loaded yet */
export const LIMITS: Limits = {
	fields: 50,
	key: 40,
	label: 80,
	help: 300,
	text: 200,
	value: 2000,
	choices: 100
};

const fixChoices = <T extends { choices?: Choice[] | null }>(f: T): T & { choices: Choice[] } => ({
	...f,
	choices: f.choices ?? []
});

const ListAnswer = v.object({
	fields: v.array(FieldDef),
	can_edit: v.boolean(),
	can_manage_server: v.boolean(),
	managed_orgs: v.optional(v.array(v.string()), []),
	sees_restricted: v.optional(v.boolean(), false),
	limits: v.looseObject(Limits.entries)
});

export interface FieldList {
	fields: FieldDef[];
	canEdit: boolean;
	canManageServer: boolean;
	/** Organizations whose fields the account defines as their owner or admin */
	managedOrgs: string[];
	seesRestricted: boolean;
	limits: Limits;
}

function toList(a: v.InferOutput<typeof ListAnswer>): FieldList {
	return {
		fields: a.fields.map(fixChoices),
		canEdit: a.can_edit,
		canManageServer: a.can_manage_server,
		managedOrgs: a.managed_orgs,
		seesRestricted: a.sees_restricted,
		limits: { ...LIMITS, ...a.limits }
	};
}

/** Whether the account defines the organization's fields, as the server's Viewer.Manages decides */
export const definesFieldsOf = (list: FieldList, orgId: string): boolean =>
	list.canManageServer || list.managedOrgs.includes(orgId);

export async function listFields(signal?: AbortSignal): Promise<FieldList> {
	return toList(await api(wrapped(ListAnswer), '/api/device-fields', { signal }));
}

const BulkResult = wrapped(
	v.looseObject({
		key: v.string(),
		changed: v.number(),
		unchanged: v.optional(v.number(), 0),
		/** Devices outside the field's organization */
		skipped: List(v.string())
	})
);
export type BulkResult = v.InferOutput<typeof BulkResult>;

/** Sets one field on many devices, or clears it (value null) */
export function bulkSetField(devices: string[], key: string, value: unknown): Promise<BulkResult> {
	const body = value === null ? { devices, key, clear: true } : { devices, key, value };
	return api(BulkResult, '/api/device-fields/bulk', { method: 'POST', body });
}

const OneField = wrapped(v.object({ field: FieldDef }));

/** One field, with how many devices have a value of it (value_count) when the account manages it */
export async function getField(id: number, signal?: AbortSignal): Promise<FieldDef> {
	return fixChoices((await api(OneField, `/api/device-fields/${id}`, { signal })).field);
}

export async function createField(body: FieldBody): Promise<FieldDef> {
	return fixChoices((await api(OneField, '/api/device-fields', { method: 'POST', body })).field);
}

export async function updateField(id: number, body: FieldBody): Promise<FieldDef> {
	return fixChoices((await api(OneField, `/api/device-fields/${id}`, { method: 'PATCH', body })).field);
}

/** Deletes a field; confirm deletes it although devices have a value (else 409 device_field_has_values) */
export async function deleteField(id: number, confirm: boolean): Promise<void> {
	await api(wrapped(v.looseObject({})), `/api/device-fields/${id}`, {
		method: 'DELETE',
		query: confirm ? { confirm: 'true' } : undefined
	});
}

/** The new order of the server's fields (orgId '') or an organization's */
export async function reorderFields(orgId: string, ids: number[]): Promise<FieldList> {
	return toList(
		await api(wrapped(ListAnswer), '/api/device-fields/order', {
			method: 'PUT',
			body: { org_id: orgId, ids }
		})
	);
}

const DeviceField = v.object({
	...FieldDef.entries,
	value: v.optional(Value, null),
	stored: v.optional(v.boolean(), false),
	updated_at: TimeMsOr0,
	can_edit: v.optional(v.boolean(), false)
});
export type DeviceField = FieldDef & {
	value: FieldValue;
	stored: boolean;
	updated_at: number;
	can_edit: boolean;
};

const DeviceAnswer = wrapped(v.object({ device_id: v.string(), fields: v.array(DeviceField) }));

/** A device's fields the account sees, in order, with the values (the default where none is stored) */
export async function getDeviceFields(deviceId: string, signal?: AbortSignal): Promise<DeviceField[]> {
	const a = await api(DeviceAnswer, `/api/devices/${encodeURIComponent(deviceId)}/fields`, { signal });
	return a.fields.map((field) => ({ ...fixChoices(field), can_edit: field.can_edit && !field.kept_by }));
}

/** Sets and clears values by key (null clears); the answer is the device's fields after it */
export async function setDeviceFields(
	deviceId: string,
	values: Record<string, FieldValue>
): Promise<DeviceField[]> {
	const a = await api(DeviceAnswer, `/api/devices/${encodeURIComponent(deviceId)}/fields`, {
		method: 'PUT',
		body: { values }
	});
	return a.fields.map((field) => ({ ...fixChoices(field), can_edit: field.can_edit && !field.kept_by }));
}

const ValuesAnswer = wrapped(
	v.object({
		keys: v.array(v.string()),
		devices: v.array(v.object({ device_id: v.string(), values: v.record(v.string(), Value) }))
	})
);

/** The values of every device the account sees, by device and key; devices without any are left out */
export async function listValues(signal?: AbortSignal): Promise<Map<string, Record<string, FieldValue>>> {
	const a = await api(ValuesAnswer, '/api/device-fields/values', { signal });
	const out = new Map<string, Record<string, FieldValue>>();
	for (const d of a.devices) if (Object.keys(d.values).length) out.set(d.device_id, d.values);
	return out;
}

/* ── Tags name:value as fields ── */

const TagDevice = v.object({
	device_id: v.string(),
	name: v.optional(v.string(), ''),
	values: v.array(v.string())
});
export type TagDevice = v.InferOutput<typeof TagDevice>;

const TagGroup = v.object({
	name: v.string(),
	key: v.string(),
	label: v.string(),
	type: Type,
	existing_key: v.optional(v.string(), ''),
	devices: v.array(TagDevice),
	values: v.array(v.string()),
	conflicts: v.optional(v.nullable(v.array(TagDevice)), []),
	too_long: v.optional(v.nullable(v.array(TagDevice)), [])
});
export type TagGroup = Omit<v.InferOutput<typeof TagGroup>, 'conflicts' | 'too_long'> & {
	conflicts: TagDevice[];
	too_long: TagDevice[];
};

const PreviewAnswer = wrapped(
	v.object({
		groups: v.array(TagGroup),
		field_count: v.number(),
		max_fields: v.number(),
		max_text: v.number()
	})
);

export interface TagPreview {
	groups: TagGroup[];
	fieldCount: number;
	maxFields: number;
}

/** Tags name:value of the devices the account sees, grouped by name, with the field each would become */
export async function tagPreview(signal?: AbortSignal): Promise<TagPreview> {
	const a = await api(PreviewAnswer, '/api/device-fields/tag-conversion', { signal });
	return {
		groups: a.groups.map((g) => ({ ...g, conflicts: g.conflicts ?? [], too_long: g.too_long ?? [] })),
		fieldCount: a.field_count,
		maxFields: a.max_fields
	};
}

/** Creates a text field per chosen name and sets each device's value from its tag; the tags stay */
export async function convertTags(
	fields: { name: string; key: string; label: string }[]
): Promise<{ fields: FieldDef[]; values: number }> {
	const a = await api(
		wrapped(v.object({ fields: v.array(FieldDef), values: v.number() })),
		'/api/device-fields/tag-conversion',
		{ method: 'POST', body: { fields } }
	);
	return { fields: a.fields.map(fixChoices), values: a.values };
}
