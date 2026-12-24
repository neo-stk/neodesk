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
	labels: { serial: string; address: string; key: string }
): { label: string; value: string }[] {
	const computer = [key.model, key.system].filter(Boolean).join(', ');
	return [
		{ label: key.name || key.model, value: key.name ? computer : key.system },
		{ label: labels.serial, value: key.serial },
		{ label: labels.address, value: key.ip },
		{ label: labels.key, value: key.fingerprint }
	].filter((fact) => fact.label && fact.value);
}
