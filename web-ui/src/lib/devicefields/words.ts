/**
 * The words of device fields: type names, the editor's problems, the yes
 * and no of a yes/no field, in the console language (strings under
 * customfields.).
 */

import type { FieldDef } from '#lib/api/deviceFields.ts';
import { t, tf } from '#lib/i18n/i18n.svelte.ts';
import type { DraftProblem, FieldType, Limits, ValueWords } from './model.ts';

export function typeName(type: FieldType): string {
	switch (type) {
		case 'text':
			return tf('customfields.type_text', 'Text');
		case 'longtext':
			return tf('customfields.type_longtext', 'Long text');
		case 'number':
			return tf('customfields.type_number', 'Number');
		case 'date':
			return tf('customfields.type_date', 'Date');
		case 'yesno':
			return tf('customfields.type_yesno', 'Yes/no');
		case 'link':
			return tf('customfields.type_link', 'Link');
		case 'choice':
			return tf('customfields.type_choice', 'Choice');
	}
}

export function typeHint(type: FieldType, limits: Pick<Limits, 'text' | 'value'>): string {
	switch (type) {
		case 'text':
			return tf('customfields.type_text_hint', 'One line, at most {max} characters.', { max: limits.text });
		case 'longtext':
			return tf('customfields.type_longtext_hint', 'Several lines, at most {max} characters.', {
				max: limits.value
			});
		case 'number':
			return tf('customfields.type_number_hint', 'A number, such as 42 or 3.5.');
		case 'date':
			return tf('customfields.type_date_hint', 'A day, picked from a calendar.');
		case 'yesno':
			return tf('customfields.type_yesno_hint', 'Yes or no.');
		case 'link':
			return tf('customfields.type_link_hint', 'An address that starts with http:// or https://.');
		case 'choice':
			return tf('customfields.type_choice_hint', 'One value from a list you set up, or several.');
	}
}

export function yesNoWords(): ValueWords {
	return {
		yes: t('common.yes'),
		no: t('common.no')
	};
}

export function problemText(p: DraftProblem | undefined, limits: Limits): string {
	switch (p) {
		case undefined:
		case '':
			return '';
		case 'key_required':
			return tf('customfields.p_key_required', 'Enter a key.');
		case 'key_invalid':
			return tf(
				'customfields.p_key_invalid',
				'Start with a lowercase letter, then use lowercase letters, digits and underscores.'
			);
		case 'key_too_long':
			return tf('customfields.p_too_long', 'At most {max} characters.', { max: limits.key });
		case 'key_taken':
			return tf('customfields.p_key_taken', 'Another field has this key.');
		case 'label_required':
			return tf('customfields.p_label_required', 'Enter a name.');
		case 'label_too_long':
		case 'choice_too_long':
			return tf('customfields.p_too_long', 'At most {max} characters.', { max: limits.label });
		case 'help_too_long':
			return tf('customfields.p_too_long', 'At most {max} characters.', { max: limits.help });
		case 'choices_required':
			return tf('customfields.p_choices_required', 'Add at least one value to the list.');
		case 'too_many_choices':
			return tf('customfields.p_too_many_choices', 'The list holds at most {max} values.', {
				max: limits.choices
			});
		case 'choice_empty':
			return tf('customfields.p_choice_empty', 'Every value of the list needs a name.');
		case 'choice_separator':
			return tf('customfields.p_choice_separator', "A value of the list can't contain a semicolon.");
		case 'choice_duplicate':
			return tf('customfields.p_choice_duplicate', 'The list has this value twice.');
		case 'required':
			return tf('customfields.p_required', 'This field is required.');
		case 'too_long':
			return tf('customfields.p_value_too_long', 'This value is too long.');
		case 'not_number':
			return tf('customfields.p_not_number', 'Enter a number, such as 42 or 3.5.');
		case 'not_date':
			return tf('customfields.p_not_date', 'Enter a date, such as 2026-12-31.');
		case 'not_link':
			return tf('customfields.p_not_link', 'Enter an address that starts with http:// or https://.');
		case 'not_choice':
			return tf('customfields.p_not_choice', 'Pick a value from the list.');
	}
}

// A Wazuh connection makes the fields it keeps with English names, help and
// agent states. The console says them in the reader's language while they
// are still the words NeoDesk gave; a name an administrator wrote stays as
// written. The stored names don't change.
const wazuhLabels: Record<string, [string, string]> = {
	wazuh_agent: ['Wazuh agent', 'wazuh_agents.agent'],
	wazuh_agent_version: ['Wazuh agent version', 'wazuh_agents.field_agent_version'],
	wazuh_agent_outdated: ['Wazuh agent outdated', 'wazuh_agents.preset_outdated'],
	wazuh_critical_vulnerabilities: ['Critical vulnerabilities', 'wazuh_agents.field_critical_vulnerabilities'],
	wazuh_high_vulnerabilities: ['High vulnerabilities', 'wazuh_agents.field_high_vulnerabilities'],
	wazuh_sca_score: ['SCA score', 'wazuh_agents.field_sca_score'],
	wazuh_serial_number: ['Serial number', 'wazuh_agents.field_serial_number']
};
/** The English names NeoDesk gives the fields a Wazuh connection keeps, by key (fields.go, state_fields.go) */
export const keptWazuhNames: Readonly<Record<string, string>> = Object.fromEntries(
	Object.entries(wazuhLabels).map(([key, [name]]) => [key, name])
);
const wazuhAgentChoices: Record<string, string> = {
	Active: 'wazuh_agents.state_active',
	Disconnected: 'wazuh_agents.state_disconnected',
	Pending: 'wazuh_agents.state_pending',
	'Never connected': 'wazuh_agents.state_never_connected',
	'No agent': 'wazuh_agents.preset_no_agent'
};

type FieldIdentity = Partial<Pick<FieldDef, 'key' | 'kept_by'>>;

function keptWazuhKey(field: FieldIdentity) {
	return field.kept_by?.startsWith('wazuh:') && field.key && Object.hasOwn(wazuhLabels, field.key)
		? field.key
		: '';
}

export function fieldLabel(field: FieldIdentity & { label?: string }): string {
	const builtIn = wazuhLabels[keptWazuhKey(field)];
	return builtIn && field.label === builtIn[0] ? t(builtIn[1]) : (field.label ?? '');
}

export function fieldHelp(field: FieldIdentity & Pick<FieldDef, 'help'>): string {
	return keptWazuhKey(field) && field.help.startsWith('Kept by a Wazuh connection')
		? t('wazuh_agents.field_help')
		: field.help;
}

export function fieldChoiceLabel(field: FieldIdentity, value: string): string {
	const key =
		keptWazuhKey(field) === 'wazuh_agent' && Object.hasOwn(wazuhAgentChoices, value)
			? wazuhAgentChoices[value]
			: undefined;
	return key ? t(key) : value;
}
