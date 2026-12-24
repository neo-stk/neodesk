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
