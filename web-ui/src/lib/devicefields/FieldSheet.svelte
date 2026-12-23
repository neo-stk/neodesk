<!--
  Add or change a device field: its name, key (typed once, read-only
  after; it follows the name until it is typed), type, the list of a choice
  field and whether it takes several values, help text, default value, and
  whether it is required, restricted or personal data.

  The checks of model.ts run before saving; what the server refuses lands
  on its field by the code (device_field_<code>). A type change that stored
  values don't fit is refused with their count (type_misfit) and changes
  nothing; the message says how many.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { ApiError } from '#lib/api/client.ts';
	import { createField, updateField, type FieldDef, type Limits } from '#lib/api/deviceFields.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import { createForm, FormError } from '#lib/ui/form.svelte.ts';
	import ChoiceEditor from './ChoiceEditor.svelte';
	import FieldInput from './FieldInput.svelte';
	import {
		changesSomething,
		draftBody,
		draftChoices,
		draftDefault,
		draftOf,
		draftProblems,
		FIELD_TYPES,
		keyFromLabel,
		type FieldDraft,
		type ValueInput
	} from './model.ts';
	import { problemText, typeHint, typeName } from './words.ts';

	interface Props {
		field: FieldDef | null;
		/** The scope of a new field: '' for the server, else the organization */
		orgId: string;
		/** The scope's name, for the title */
		scopeName: string;
		/** Whether the account sees restricted fields: only then it can open one */
		canOpen?: boolean;
		limits: Limits;
		/** Keys a new field of the scope can't take */
		taken: ReadonlySet<string>;
		onclose: () => void;
		onsaved: (field: FieldDef, created: boolean) => void;
	}

	let { field, orgId, scopeName, canOpen = true, limits, taken, onclose, onsaved }: Props = $props();

	const before = untrack(() => field);
	const creating = !before;
	/** A restricted field of an account that doesn't see its values: its type, list and restriction stay */
	const closed = !!before?.restricted && !untrack(() => canOpen);

	/** The server's refusal codes, by the input they are about */
	const REFUSED: Record<string, keyof FieldDraft> = {
		device_field_bad_key: 'key',
		device_field_key_taken: 'key',
		device_field_label_required: 'label',
		device_field_label_too_long: 'label',
		device_field_bad_type: 'type',
		device_field_type_misfit: 'type',
		device_field_help_too_long: 'help',
		device_field_choices_required: 'choices',
		device_field_too_many_choices: 'choices',
		device_field_choice_label_required: 'choices',
		device_field_choice_label_separator: 'choices',
		device_field_choice_duplicate: 'choices',
		device_field_bad_default: 'defaultText'
	};

	const form = createForm<FieldDraft>({
		initial: untrack(() => draftOf(before, orgId)),
		validate: (v) => {
			const p = draftProblems(v, limits, taken, creating);
			if (!p) return null;
			return {
				key: problemText(p.key, limits) || undefined,
				label: problemText(p.label, limits) || undefined,
				help: problemText(p.help, limits) || undefined,
				choices: problemText(p.choices, limits) || undefined,
				defaultText: problemText(p.default, limits) || undefined
			};
		},
		submit: async (v) => {
			const body = draftBody(v, before);
			if (before && !changesSomething(body)) {
				onclose();
				return;
			}
			try {
				const saved = before ? await updateField(before.id, body) : await createField(body);
				onsaved(saved, creating);
			} catch (err) {
				if (err instanceof ApiError && err.code && REFUSED[err.code]) {
					throw new FormError(err.message, REFUSED[err.code]);
				}
				throw err;
			}
		}
	});

	const v = $derived(form.values);
	const problems = $derived(draftProblems(v, limits, taken, creating));

	/** The draft as a field, for the default value's input */
	const defaultField = $derived({
		type: v.type,
		multiple: v.type === 'choice' && v.multiple,
		choices: draftChoices(v),
		label: tf('customfields.default_value', 'Default value')
	});

	function setDefault(input: ValueInput) {
		if (v.type !== 'choice') {
			form.values.defaultText = Array.isArray(input) ? (input[0] ?? '') : input;
			return;
		}
		const labels = (Array.isArray(input) ? input : [input]).map((l) => l.toLowerCase());
		form.values.defaultChoices = v.choices
			.filter((c) => labels.includes(c.label.trim().toLowerCase()))
			.map((c) => c.k);
	}

	function onLabel(label: string) {
		form.values.label = label;
		if (creating && !v.keyTouched) form.values.key = keyFromLabel(label, limits.key);
	}

	const typeOptions = $derived(FIELD_TYPES.map((x) => ({ value: x, label: typeName(x) })));
	const title = $derived(
		!creating
			? tf('customfields.edit_title', 'Change field {name}', { name: before?.label ?? '' })
			: orgId
				? tf('customfields.add_title', 'Add a field to {scope}', { scope: scopeName })
				: tf('customfields.add_title_server', 'Add a server field')
	);
	const subtitle = $derived(
		(before?.org_id ?? orgId)
			? tf(
					'customfields.sheet_desc',
					'A field every device of {scope} has. People with the permission to edit device fields set its values on the device page.',
					{ scope: scopeName }
				)
			: tf(
					'customfields.sheet_desc_server',
					'A field every device of this server has. People with the permission to edit device fields set its values on the device page.'
				)
	);
</script>

<Sheet
	{title}
	{subtitle}
	status={form.status.message}
	statusTone={form.status.state === 'error' ? 'error' : 'neutral'}
	class="device-field-sheet"
	wide
	{onclose}
>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		<Field
			id="device-field-label"
			label={tf('customfields.label', 'Name')}
			hint={tf(
				'customfields.label_hint',
				'What people see, such as Customer or Warranty until. At most {max} characters.',
				{
					max: limits.label
				}
			)}
			error={form.errors.label}
			required
		>
			{#snippet children(f)}
				<Input
					{...f}
					maxlength={limits.label}
					autocomplete="off"
					data-autofocus
					bind:value={() => v.label, onLabel}
				/>
			{/snippet}
		</Field>

		{#if creating}
			<Field
				id="device-field-key"
				label={tf('customfields.key', 'Key')}
				hint={tf(
					'customfields.key_hint',
					"For the command line, the API and CSV: lowercase letters, digits and underscores, at most {max}. It can't change later.",
					{ max: limits.key }
				)}
				error={form.errors.key}
				width="medium"
				required
			>
				{#snippet children(f)}
					<Input
						{...f}
						class="mono"
						maxlength={limits.key}
						autocomplete="off"
						spellcheck={false}
						bind:value={
							() => v.key,
							(k) => {
								form.values.key = String(k ?? '');
								form.values.keyTouched = true;
							}
						}
					/>
				{/snippet}
			</Field>
		{:else}
			<div class="key-line">
				<span class="key-label">{tf('customfields.key', 'Key')}</span>
				<code class="key-value">{v.key}</code>
				<span class="key-hint">{tf('customfields.key_fixed', "The key can't change.")}</span>
			</div>
		{/if}

		<Field
			id="device-field-type"
			label={tf('customfields.type', 'Type')}
			hint={typeHint(v.type, limits) +
				(!creating && before && v.type !== before.type
					? ' ' +
						tf(
							'customfields.type_change_hint',
							"Every stored value must fit the new type; if one doesn't, nothing changes."
						)
					: '')}
			error={form.errors.type}
			width="medium"
		>
			{#snippet children(f)}
				<Select {...f} options={typeOptions} disabled={closed} bind:value={form.values.type} />
			{/snippet}
		</Field>

		{#if v.type === 'choice' && !closed}
			<FormSection title={tf('customfields.choices', 'Values of the list')}>
				<ChoiceEditor
					id="device-field-choices"
					bind:choices={form.values.choices}
					{limits}
					error={form.errors.choices}
					errorIndex={problems?.choiceIndex}
				/>
				<Checkbox
					id="device-field-multiple"
					label={tf('customfields.multiple', 'Several values')}
					hint={tf('customfields.multiple_hint', 'A device can have more than one value of the list.')}
					bind:checked={form.values.multiple}
				/>
			</FormSection>
		{/if}

		<Field
			id="device-field-help"
			label={tf('customfields.help', 'Help text')}
			hint={tf(
				'customfields.help_hint',
				'Shown with the field on the device page. At most {max} characters.',
				{
					max: limits.help
				}
			)}
			error={form.errors.help}
		>
			{#snippet children(f)}
				<Input {...f} maxlength={limits.help} autocomplete="off" bind:value={form.values.help} />
			{/snippet}
		</Field>

		<Field
			id="device-field-default"
			label={tf('customfields.default_value', 'Default value')}
			hint={tf(
				'customfields.default_hint',
				'The value a device has until someone sets one. Leave it empty for none.'
			)}
			error={form.errors.defaultText}
		>
			{#snippet children(f)}
				<FieldInput
					field={defaultField}
					bind:value={() => draftDefault(v), setDefault}
					{limits}
					id={f.id}
					describedby={f.describedby}
					invalid={f.invalid}
				/>
			{/snippet}
		</Field>

		<FormSection title={tf('customfields.rules', 'Rules')}>
			<Checkbox
				id="device-field-required"
				label={tf('customfields.required', 'Required')}
				hint={tf('customfields.required_hint', "A device's value can be changed but not cleared.")}
				bind:checked={form.values.required}
			/>
			<Checkbox
				id="device-field-restricted"
				label={tf('customfields.restricted', 'Restricted')}
				hint={tf(
					'customfields.restricted_hint',
					'Only accounts with the permission to see restricted device fields see the field and its values, such as a contract price. The audit log says only that a value changed.'
				)}
				disabled={closed}
				bind:checked={form.values.restricted}
			/>
			<Checkbox
				id="device-field-personal"
				label={tf('customfields.personal', 'Personal data')}
				hint={tf(
					'customfields.personal_hint',
					"The values name or describe a person, such as the user of a laptop. An account's personal data export has the values it entered."
				)}
				bind:checked={form.values.personal}
			/>
		</FormSection>
	</form>
	{#snippet footer()}
		<Button class="sheet-footer-start" onclick={onclose}>{t('actions.cancel')}</Button>
		<Button variant="primary" type="submit" form={form.id} busy={form.busy}
			>{creating ? tf('customfields.add', 'Add field') : t('actions.save')}</Button
		>
	{/snippet}
</Sheet>

<style>
	form {
		display: flex;
		flex-direction: column;
		gap: var(--space-4);
	}
	form :global(.form-input.mono) {
		font-family: var(--mono);
	}
	.key-line {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: var(--space-1) var(--space-3);
	}
	.key-label {
		font-weight: var(--strong);
	}
	.key-value {
		font-family: var(--mono);
	}
	.key-hint {
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
</style>
