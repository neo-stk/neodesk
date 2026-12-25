/**
 * Browser keys as X11 key symbols, which the Guacamole protocol names keys
 * by: guacd finds the remote's key (and the Shift or AltGr it needs) for a
 * symbol by itself.
 */

/** KeyboardEvent.key to the symbol: [standard or left, right, numeric keypad] */
const NAMED: Record<string, [number, number?, number?]> = {
	Backspace: [0xff08],
	Tab: [0xff09],
	Enter: [0xff0d, undefined, 0xff8d],
	Pause: [0xff13],
	ScrollLock: [0xff14],
	Escape: [0xff1b],
	Home: [0xff50, undefined, 0xff95],
	ArrowLeft: [0xff51, undefined, 0xff96],
	ArrowUp: [0xff52, undefined, 0xff97],
	ArrowRight: [0xff53, undefined, 0xff98],
	ArrowDown: [0xff54, undefined, 0xff99],
	PageUp: [0xff55, undefined, 0xff9a],
	PageDown: [0xff56, undefined, 0xff9b],
	End: [0xff57, undefined, 0xff9c],
	Clear: [0xff0b, undefined, 0xff9d],
	Insert: [0xff63, undefined, 0xff9e],
	Delete: [0xffff, undefined, 0xff9f],
	PrintScreen: [0xff61],
	ContextMenu: [0xff67],
	NumLock: [0xff7f],
	CapsLock: [0xffe5],
	Shift: [0xffe1, 0xffe2],
	Control: [0xffe3, 0xffe4],
	Alt: [0xffe9, 0xffea],
	Meta: [0xffeb, 0xffec],
	OS: [0xffeb, 0xffec]
};

/** The numeric keypad's characters */
const KEYPAD = '*+,-./0123456789';
const KEYPAD_FIRST = 0xffaa;

export const KEYSYM = {
	tab: 0xff09,
	enter: 0xff0d,
	delete: 0xffff,
	control: 0xffe3,
	alt: 0xffe9
} as const;

/** The symbol of a character */
export function charKeysym(char: string): number {
	const code = char.codePointAt(0) ?? 0;
	if (code === 0x0a || code === 0x0d) return KEYSYM.enter;
	if (code === 0x09) return KEYSYM.tab;
	// Latin-1 characters are their own symbols, the others carry their code point
	return (code >= 0x20 && code <= 0x7e) || (code >= 0xa0 && code <= 0xff) ? code : 0x01000000 | code;
}

/** The symbol of a pressed key; null for keys the remote gets nothing for (dead keys, AltGr itself, media keys) */
export function eventKeysym(event: Pick<KeyboardEvent, 'key' | 'location'>): number | null {
	const { key, location } = event;
	if (Array.from(key).length === 1) {
		const pad = location === 3 ? KEYPAD.indexOf(key) : -1;
		return pad >= 0 ? KEYPAD_FIRST + pad : charKeysym(key);
	}
	const named = Object.hasOwn(NAMED, key) ? NAMED[key] : undefined;
	if (named) return (location === 2 ? named[1] : location === 3 ? named[2] : undefined) ?? named[0];
	const f = /^F(\d{1,2})$/.exec(key);
	return f && Number(f[1]) >= 1 && Number(f[1]) <= 24 ? 0xffbd + Number(f[1]) : null;
}

/** guacd's RDP keyboard layouts by language, or by language and region where the region has its own */
const LAYOUTS: Record<string, string> = {
	da: 'da-dk-qwerty',
	de: 'de-de-qwertz',
	'de-ch': 'de-ch-qwertz',
	'de-li': 'de-ch-qwertz',
	'en-gb': 'en-gb-qwerty',
	'en-ie': 'en-gb-qwerty',
	es: 'es-latam-qwerty',
	'es-es': 'es-es-qwerty',
	fr: 'fr-fr-azerty',
	'fr-be': 'fr-be-azerty',
	'fr-ch': 'fr-ch-qwertz',
	hu: 'hu-hu-qwertz',
	it: 'it-it-qwerty',
	ja: 'ja-jp-qwerty',
	nb: 'no-no-qwerty',
	no: 'no-no-qwerty',
	pl: 'pl-pl-qwerty',
	'pt-br': 'pt-br-qwerty',
	sv: 'sv-se-qwerty',
	tr: 'tr-tr-qwerty'
};

/**
 * The keyboard layout to ask an RDP computer for: the one of the browser's
 * language. guacd presses its keys, and sends characters it lacks as text,
 * which older RDP servers for Linux ignore.
 */
export function rdpLayout(language: string): string {
	const tag = language.toLowerCase();
	// Spanish without a region is Spain's
	if (tag === 'es') return 'es-es-qwerty';
	return LAYOUTS[tag] ?? LAYOUTS[tag.split('-')[0] ?? ''] ?? 'en-us-qwerty';
}
