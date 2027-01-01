/**
 * The device fields a Wazuh connection keeps are named in English when the
 * server makes them. The console says their names, help and agent states
 * in the reader's language as long as nobody renamed them; this checks
 * that every field, help text and choice the Go code makes has its words,
 * so a renamed field on the server doesn't fall back to English unnoticed.
 */
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterAll, describe, expect, it } from 'vitest';
import { setStrings } from '#lib/i18n/i18n.svelte.ts';
import { fieldChoiceLabel, fieldHelp, fieldLabel, keptWazuhNames } from '#lib/devicefields/words.ts';
import { shownValues } from '#lib/devicefields/model.ts';
import { fieldOptions } from '#lib/people/reports.ts';

const pkg = resolve(__dirname, '../../../../neodesk-server/console/wazuh');
const go = ['fields.go', 'state_fields.go']
	.map((file) => readFileSync(resolve(pkg, file), 'utf8'))
	.join('\n');
const lang = (code: string) =>
	JSON.parse(
		readFileSync(
			resolve(__dirname, `../../../../neodesk-server/console/static/files/lang/${code}.json`),
			'utf8'
		)
	);

/** The Go constant names of the kept fields and their keys: FieldAgent = "wazuh_agent" */
const keys = new Map(
	[...go.matchAll(/^\s*(Field\w+)\s*=\s*"(wazuh_\w+)"$/gm)].map(([, name, key]) => [name, key])
);
/** Each kept field as the server makes it: its key and English label */
const made = [
	...go.matchAll(/Key: new\((Field\w+)\), Label: new\("([^"]+)"\)/g),
	...go.matchAll(/keptStateInput\(org, (Field\w+), "([^"]+)"/g)
].map(([, name, label]) => ({ key: keys.get(name ?? '') ?? name, label: label ?? '' }));
const helps = [
	...go.matchAll(/const keptHelp = "([^"]+)"/g),
	...go.matchAll(/Help: new\("([^"]+)"\)/g)
].map(([, help]) => help ?? '');
const choices = [...go.matchAll(/^\s*\{"\w*", "([^"]+)"\},$/gm)].map(([, label]) => label ?? '');

afterAll(() => setStrings('en', 'ltr', {}));

describe('kept Wazuh device fields', () => {
	it('finds the fields, help texts and agent states in the Go code', () => {
		expect(made.map((f) => f.key).sort()).toEqual([...keys.values()].sort());
		expect(made.length).toBeGreaterThanOrEqual(6);
		expect(helps.length).toBeGreaterThanOrEqual(2);
		expect(choices).toContain('Never connected');
	});

	it('translates from the same names the server gives the kept fields', () => {
		// A server default that changes leaves the fields made before with the
		// old name: keep the old English name here too, or they show in English
		expect(Object.fromEntries(made.map((f) => [f.key, f.label]))).toEqual(keptWazuhNames);
	});

	for (const code of ['de', 'fr']) {
		it(`says every name, help text and agent state in ${code}`, () => {
			setStrings(code, 'ltr', lang(code));
			const english: string[] = [];
			for (const f of made) {
				const field = { key: f.key, kept_by: 'wazuh:wzc_a', label: f.label };
				if (fieldLabel(field) === f.label) english.push(`label ${f.key}: ${f.label}`);
				for (const help of helps)
					if (fieldHelp({ ...field, help }) === help) english.push(`help ${f.key}: ${help}`);
				if (f.key === 'wazuh_agent')
					for (const choice of choices)
						if (fieldChoiceLabel(field, choice) === choice) english.push(`choice ${choice}`);
			}
			expect(english).toEqual([]);
		});
	}

	it('keeps a name an administrator gave and fields nobody keeps', () => {
		setStrings('de', 'ltr', lang('de'));
		const kept = { key: 'wazuh_agent_version', kept_by: 'wazuh:wzc_a' };
		expect(fieldLabel({ ...kept, label: 'Agentenstand' })).toBe('Agentenstand');
		expect(fieldLabel({ ...kept, label: 'Wazuh agent version' })).toBe('Wazuh-Agentenversion');
		expect(fieldLabel({ ...kept, kept_by: '', label: 'Wazuh agent version' })).toBe('Wazuh agent version');
		expect(fieldHelp({ ...kept, help: 'Set by IT.' })).toBe('Set by IT.');
		expect(fieldChoiceLabel({ key: 'wazuh_agent', kept_by: '' }, 'Active')).toBe('Active');
	});

	it('names kept fields and their states in the reader language on the pages that only read them', () => {
		setStrings('de', 'ltr', lang('de'));
		const agent = {
			key: 'wazuh_agent',
			kept_by: 'wazuh:wzc_a',
			label: 'Wazuh agent',
			type: 'choice' as const,
			multiple: false,
			choices: [{ id: 1, label: 'Never connected' }]
		};
		const own = { ...agent, key: 'room', kept_by: '', label: 'Room', type: 'text' as const, choices: [] };
		// Hardware, Help requests and the ticket sheet read shownValues
		const shown = shownValues(
			[agent, own],
			{ wazuh_agent: 'Never connected', room: 'B 12' },
			{
				yes: 'Ja',
				no: 'Nein'
			}
		);
		expect(shown.map((v) => `${v.label}: ${v.text}`)).toEqual([
			`${lang('de').wazuh_agents.agent}: ${lang('de').wazuh_agents.state_never_connected}`,
			'Room: B 12'
		]);
		// the report field picker
		expect(fieldOptions([agent, own]).map((o) => o.label)).toEqual([lang('de').wazuh_agents.agent, 'Room']);
	});
});
