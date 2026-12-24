// @vitest-environment node
/**
 * Session approval's three modes in every console language: the choices
 * (policies.mode_attended, mode_unattended, mode_ask) and the help under
 * the setting (policies.help_mode) use the same names, so the help
 * explains the choices the admin sees. Attended means someone is at the
 * computer and must accept; the machine translations that said "took
 * part" or "visited" instead are gone.
 */
import fs from 'node:fs';
import path from 'node:path';
import { describe, expect, test } from 'vitest';

const langDir = path.resolve(__dirname, '../../../../neodesk-server/console/static/files/lang');
const langs = fs
	.readdirSync(langDir)
	.filter((f) => f.endsWith('.json'))
	.map((f) => f.slice(0, -5))
	.sort();
const policies = (code: string): Record<string, string> =>
	JSON.parse(fs.readFileSync(path.join(langDir, `${code}.json`), 'utf8')).policies;

/** A choice's name: the part before its explanation ("Attended: ...", "Asistido (...)") */
const nameOf = (label: string) => label.split(/[:：(（]/)[0]!.trim();

/** Words that said something else than "someone is at the computer" or "connect without asking" */
const WRONG: Record<string, string[]> = {
	ar: ['حضر:'],
	da: ['Deltog'],
	fi: ['Osallistunut', 'Vartioimaton'],
	hi: ['भाग लिया'],
	hu: ['Részt vett'],
	id: ['Dihadiri'],
	nb: ['Deltok'],
	ro: ['A participat'],
	sv: ['Deltog'],
	th: ['เข้าร่วม', 'ไม่ต้องใส่ข้อมูล'],
	tr: ['Katıldınız'],
	uk: ['Відвідував'],
	vi: ['Đã tham dự']
};

describe('Session approval modes in every language', () => {
	test('there are 26 languages', () => {
		expect(langs).toHaveLength(26);
	});

	test.each(langs)('%s: the help names each mode as the choices do', (code) => {
		const p = policies(code);
		for (const key of ['mode_attended', 'mode_unattended', 'mode_ask']) {
			const name = nameOf(p[key]!);
			expect(name, `${code} ${key}`).not.toBe('');
			// The name, then its colon (French puts a space before it)
			expect(p.help_mode, `${code} ${key} "${name}"`).toMatch(
				new RegExp(`${name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}\\s?[:：]`)
			);
		}
	});

	test.each(Object.keys(WRONG))('%s: no mode is named with a wrong word', (code) => {
		const p = policies(code);
		for (const word of WRONG[code]!)
			for (const key of ['mode_attended', 'mode_unattended', 'help_mode'])
				expect(p[key], `${code} ${key}`).not.toContain(word);
	});
});

/** Every string of a language file by its dotted key */
function flat(o: Record<string, unknown>, prefix = '', out: Record<string, string> = {}) {
	for (const [k, v] of Object.entries(o)) {
		if (v && typeof v === 'object') flat(v as Record<string, unknown>, `${prefix}${k}.`, out);
		else if (typeof v === 'string') out[`${prefix}${k}`] = v;
	}
	return out;
}
const strings = (code: string) =>
	flat(JSON.parse(fs.readFileSync(path.join(langDir, `${code}.json`), 'utf8')));

describe('the Session approval choices are translated', () => {
	const en = policies('en');
	const DROPDOWN = ['not_set_option', 'mode_attended', 'mode_unattended', 'mode_ask'];

	test.each(langs.filter((c) => c !== 'en'))('%s: no choice is left in English', (code) => {
		const p = policies(code);
		for (const key of [...DROPDOWN, 'not_set_short', 'not_set_word', 'not_set_list'])
			expect(p[key], `${code} ${key}`).not.toBe(en[key]);
	});
});

describe('Hindi says unattended access with the Unattended mode name', () => {
	const hi = strings('hi');
	const en = strings('en');
	// The mode name without "के" ("without presence"), as the other strings use it
	const word = 'बिना उपस्थिति';

	test('the mode name carries the word', () => {
		expect(hi['policies.mode_unattended']).toContain(word);
	});

	test('the old words are gone, outside the unused organization keys', () => {
		for (const [key, text] of Object.entries(hi)) {
			if (key.startsWith('organizations.policy_')) continue;
			for (const old of ['अप्राप्य', 'अनअटेंडेड', 'बिना निगरानी'])
				expect(text, `hi ${key}`).not.toContain(old);
		}
	});

	test('every string about unattended access or sessions uses it', () => {
		const about = Object.keys(en).filter(
			(k) => /unattended (access|session|passwords)/i.test(en[k]!) && !k.startsWith('organizations.policy_')
		);
		expect(about.length).toBeGreaterThan(10);
		for (const key of about) expect(hi[key], `hi ${key}`).toContain(word);
	});
});
