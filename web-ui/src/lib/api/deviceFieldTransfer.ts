/**
 * Device fields moved in and out: the CSV export and import of values
 * (GET /api/device-fields/export, POST /api/device-fields/import) and the
 * presets of enrollment tokens (GET /api/panel/tokens/{id}/field-presets;
 * they are set through the token's create and update). Reading needs
 * device.view, importing and presets device.fields_edit. Restricted
 * fields and other organizations' fields are left out for accounts that
 * may not see them.
 */

import * as v from 'valibot';
import { ApiError, api, clientMessages, wrapped } from './client.ts';
import { List } from './lists.ts';

const Text = v.optional(
	v.pipe(
		v.nullable(v.union([v.string(), v.number()])),
		v.transform((s) => (s === null ? '' : String(s)))
	),
	''
);
const Flag = v.optional(
	v.pipe(
		v.nullable(v.boolean()),
		v.transform((b) => !!b)
	),
	false
);

export const FieldChoice = v.looseObject({ id: v.number(), label: Text });

/** A field definition, as much as these pages need of it */
export const FieldDef = v.looseObject({
	id: v.number(),
	key: Text,
	label: Text,
	type: Text,
	org_id: Text,
	required: Flag,
	restricted: Flag,
	multiple: Flag,
	choices: List(FieldChoice)
});
export type FieldDef = v.InferOutput<typeof FieldDef>;

const FieldList = v.looseObject({
	fields: List(FieldDef),
	can_edit: Flag
});

/** The fields the account sees, the server's first */
export async function listFieldDefs(signal?: AbortSignal): Promise<{ fields: FieldDef[]; canEdit: boolean }> {
	const out = await api(wrapped(FieldList), '/api/device-fields', { signal });
	return { fields: out.fields, canEdit: out.can_edit };
}

export type Separator = 'comma' | 'semicolon';

/**
 * The export as a file: every device the account sees, the fields it
 * sees. The name comes from Content-Disposition. Errors arrive as JSON.
 */
export async function exportValues(sep: Separator): Promise<{ blob: Blob; filename: string }> {
	let res: Response;
	try {
		res = await fetch(`/api/device-fields/export?sep=${sep}`, { credentials: 'same-origin' });
	} catch {
		throw new ApiError(clientMessages.network, 0);
	}
	if (!res.ok) {
		let message = clientMessages.failed.replace('{status}', String(res.status));
		try {
			const body = (await res.json()) as { error?: unknown };
			if (typeof body.error === 'string' && body.error) message = body.error;
		} catch {
			/* not JSON */
		}
		throw new ApiError(res.status === 403 ? clientMessages.permission : message, res.status);
	}
	const blob = await res.blob();
	const match = (res.headers.get('Content-Disposition') ?? '').match(/filename="?([^";]+)"?/i);
	return { blob, filename: match?.[1] || 'device-fields.csv' };
}

const Problem = v.looseObject({ key: Text, code: Text, error: Text, value: Text });

const Change = v.looseObject({ key: Text, old: Text, new: Text });

const Row = v.looseObject({
	line: v.number(),
	device_id: Text,
	changes: List(Change),
	problems: List(Problem),
	warnings: List(Problem)
});
export type ImportRow = v.InferOutput<typeof Row>;

export const ImportPlan = v.looseObject({
	columns: List(v.string()),
	unknown_columns: List(v.string()),
	rows: List(Row),
	lines: v.optional(v.number(), 0),
	changes: v.optional(v.number(), 0),
	bad_rows: v.optional(v.number(), 0),
	unchanged: v.optional(v.number(), 0),
	plan_id: Text,
	applied: Flag,
	changed: v.optional(v.number(), 0),
	skipped: v.optional(v.number(), 0)
});
export type ImportPlan = v.InferOutput<typeof ImportPlan>;

export interface ImportOptions {
	/** Change nothing, answer what would change */
	dryRun?: boolean;
	/** Import the lines without problems, leave the others out */
	skipBadRows?: boolean;
	/** The dry run's plan: the import refuses when it now comes out different */
	planId?: string;
}

/** Sends the file: a dry run, or the import */
export function importValues(file: File, opts: ImportOptions): Promise<ImportPlan> {
	const form = new FormData();
	form.append('file', file);
	return api(wrapped(ImportPlan), '/api/device-fields/import', {
		method: 'POST',
		body: form,
		query: {
			dry_run: opts.dryRun ? 'true' : undefined,
			skip_bad_rows: opts.skipBadRows ? 'true' : undefined,
			plan_id: opts.planId || undefined
		}
	});
}

/** A preset as the token routes give it: text, a number, yes/no, or labels of a choice field */
export type PresetValue = string | number | boolean | string[] | null;

/** The presets of a token the account sees, by field key */
export async function tokenPresets(id: string, signal?: AbortSignal): Promise<Record<string, PresetValue>> {
	const out = await api(
		wrapped(v.looseObject({ field_presets: v.optional(v.nullable(v.record(v.string(), v.unknown())), {}) })),
		`/api/panel/tokens/${encodeURIComponent(id)}/field-presets`,
		{ signal }
	);
	return (out.field_presets ?? {}) as Record<string, PresetValue>;
}

/** A preset as the dialog's text field shows it */
export function presetText(value: PresetValue | undefined): string {
	if (value === null || value === undefined) return '';
	if (Array.isArray(value)) return value.join('; ');
	return String(value);
}

/**
 * The fields a token of the organization org ('' for none) can preset:
 * the server's, and that organization's.
 */
export function presetFields(fields: FieldDef[], org: string): FieldDef[] {
	return fields.filter((f) => !f.org_id || f.org_id === org);
}

/**
 * field_presets for a token's create or update: every field the dialog
 * showed, its text or null (no preset). Nothing when no field was shown.
 */
export function presetBody(
	fields: FieldDef[],
	values: Record<string, string>
): Record<string, string | null> | undefined {
	if (!fields.length) return undefined;
	const out: Record<string, string | null> = {};
	for (const f of fields) {
		const text = (values[f.key] ?? '').trim();
		out[f.key] = text ? text : null;
	}
	return out;
}
