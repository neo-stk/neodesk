/** What the page shows of a background service's key, without a DOM */

interface ShownKey {
	fingerprint: string;
	name: string;
	model: string;
	serial: string;
	system: string;
	ip: string;
}

/** The computer that asks and its key; what the computer didn't say is left out */
export function serviceFacts(
	key: ShownKey,
	labels: { hostname: string; platform: string; serial: string; address: string; key: string }
): { label: string; value: string }[] {
	return [
		{ label: labels.hostname, value: key.name },
		{ label: labels.platform, value: [key.model, key.system].filter(Boolean).join(', ') },
		{ label: labels.serial, value: key.serial },
		{ label: labels.address, value: key.ip },
		{ label: labels.key, value: key.fingerprint }
	].filter((fact) => fact.value);
}

interface AskingKey {
	changed: boolean;
	replaces: boolean;
}

/** Why somebody has to look at a key before they approve it */
export function doubts(key: AskingKey): ('service_key.replaces' | 'service_key.changed')[] {
	return [
		...(key.replaces ? (['service_key.replaces'] as const) : []),
		...(key.changed ? (['service_key.changed'] as const) : [])
	];
}

/** The keys that are ticked at first: a doubtful one is approved only by whoever ticks it */
export function pickedAtFirst(keys: readonly (AskingKey & { device_id: string })[]): Set<string> {
	return new Set(keys.filter((key) => !doubts(key).length).map((key) => key.device_id));
}
