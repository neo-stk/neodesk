/**
 * The device field values of every device the account sees, for the pages
 * that list devices read-only (Hardware, help requests): the definitions
 * once (GET /api/device-fields) and the values once
 * (GET /api/device-fields/values). Nothing loads for an account without
 * device.view, and a failure leaves the values empty: the pages work as
 * before without them.
 */

import { listFields, listValues, type FieldDef, type FieldValue } from '#lib/api/deviceFields.ts';
import { can } from '#lib/state/session.svelte.ts';
import { shownValues, type ShownValue } from './model.ts';
import { yesNoWords } from './words.ts';

export class DeviceFieldValues {
	fields = $state.raw<FieldDef[]>([]);
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- replaced whole on each load, never changed in place
	values = $state.raw<Map<string, Record<string, FieldValue>>>(new Map());
	#seq = 0;

	async load(signal?: AbortSignal): Promise<void> {
		if (!can('device.view')) return;
		const n = ++this.#seq;
		try {
			const [list, values] = await Promise.all([listFields(signal), listValues(signal)]);
			if (n !== this.#seq) return;
			this.fields = list.fields;
			this.values = values;
		} catch {
			if (n !== this.#seq) return;
			this.fields = [];
			// eslint-disable-next-line svelte/prefer-svelte-reactivity -- replaced whole, as above
			this.values = new Map();
		}
	}

	/** A device's values to read, in the order of the fields */
	of(deviceId: string): ShownValue[] {
		return shownValues(this.fields, this.values.get(deviceId), yesNoWords());
	}
}
