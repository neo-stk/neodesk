/**
 * Device fields (routes/devicefields): the fields an admin defines for
 * devices, as the device list uses them: the definitions the account
 * sees, and setting one field on many devices at once. The values come
 * with the device list (Device.fields).
 */

import * as v from 'valibot';
import { api, wrapped } from './client.ts';
import { List } from './lists.ts';

export const FIELD_TYPES = ['text', 'longtext', 'number', 'date', 'yesno', 'link', 'choice'] as const;
export type FieldType = (typeof FIELD_TYPES)[number];

export const FieldChoice = v.looseObject({ id: v.number(), label: v.string() });
export type FieldChoice = v.InferOutput<typeof FieldChoice>;

export const FieldDef = v.looseObject({
	id: v.number(),
	org_id: v.optional(v.string(), ''),
	key: v.string(),
	label: v.string(),
	type: v.picklist(FIELD_TYPES),
	help: v.optional(v.string(), ''),
	default: v.optional(v.unknown(), null),
	required: v.optional(v.boolean(), false),
	restricted: v.optional(v.boolean(), false),
	multiple: v.optional(v.boolean(), false),
	choices: List(FieldChoice),
	position: v.optional(v.number(), 0),
	/** The integration that keeps the field's values ("wazuh:<connection>"); absent or '' for none */
	kept_by: v.optional(v.string())
});
export type FieldDef = v.InferOutput<typeof FieldDef>;

export const FieldList = wrapped(
	v.looseObject({
		fields: v.array(FieldDef),
		/** Sets values (device.fields_edit) */
		can_edit: v.optional(v.boolean(), false),
		/** Sees restricted fields and their values (device.fields_restricted) */
		sees_restricted: v.optional(v.boolean(), false)
	})
);
export type FieldList = v.InferOutput<typeof FieldList>;

/** The fields the account sees, the server's first, then each organization's */
export function listDeviceFields(signal?: AbortSignal): Promise<FieldList> {
	return api(FieldList, '/api/device-fields', { signal });
}

export const BulkResult = wrapped(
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
