<!--
  Fields: the device fields the person sees on this device (Settings ›
  Device fields defines them), in their order. Reading: each field's name,
  its help text, the value (a link opens in a new tab), or the default
  marked as one when the device has no value of its own; restricted fields
  carry a small marker. Change values (device.fields_edit, not on a
  deleted device) turns the list into inputs by type; Save sends only the
  values that changed, and a refused value says why under its own input.
  A required field is marked and can't be emptied.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { ApiError } from '#lib/api/client.ts';
	import { LIMITS, setDeviceFields, type DeviceField, type FieldValue } from '#lib/api/deviceFields.ts';
	import FieldInput from '#lib/devicefields/FieldInput.svelte';
	import {
		formatValue,
		inputOf,
		isLink,
		valueOf,
		valueProblem,
		type ValueInput
	} from '#lib/devicefields/model.ts';
	import {
		fieldChoiceLabel,
		fieldHelp,
		fieldLabel,
		problemText,
		yesNoWords
	} from '#lib/devicefields/words.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Field from '#lib/ui/Field.svelte';
	import States from '#lib/ui/States.svelte';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { devicesChanged } from '../actions.svelte.ts';
	import type { PanelData } from '../panel-data.svelte.ts';
	import type { PanelDevice } from '../panel-logic.ts';
	import PanelSection from './PanelSection.svelte';

	let { device, data }: { device: PanelDevice; data: PanelData } = $props();

	const fields = $derived(data.fields.value ?? []);
	const editable = $derived(!device.soft_deleted && fields.some((f) => f.can_edit));
	const words = $derived(yesNoWords());

	/** The inputs while changing values, by key; null while reading */
	let inputs = $state<Record<string, ValueInput> | null>(null);
	let initial: Record<string, ValueInput> = {};
	let errors = $state<Record<string, string>>({});
	let busy = $state(false);

	$effect(() => {
		untrack(() => {
			if (data.fields.state === 'idle') void data.loadFields();
		});
	});

	/** A device without a value of its own starts empty; the default shows as the placeholder */
	function inputOfField(f: DeviceField): ValueInput {
		return f.stored ? inputOf(f, f.value) : inputOf(f, null);
	}

	function begin() {
		const next: Record<string, ValueInput> = {};
		for (const f of fields) next[f.key] = inputOfField(f);
		initial = structuredClone(next);
		inputs = next;
		errors = {};
	}

	function cancel() {
		inputs = null;
		errors = {};
	}

	const same = (a: ValueInput | undefined, b: ValueInput | undefined) =>
		JSON.stringify(a) === JSON.stringify(b);

	async function save() {
		const now = inputs;
		if (!now || busy) return;
		const changed: Record<string, FieldValue> = {};
		const problems: Record<string, string> = {};
		for (const f of fields) {
			const input = now[f.key] ?? '';
			if (same(input, initial[f.key])) continue;
			const p = valueProblem(f, input, LIMITS, f.required);
			if (p) problems[f.key] = problemText(p, LIMITS);
			else changed[f.key] = valueOf(f, input);
		}
		errors = problems;
		if (Object.keys(problems).length) return;
		if (!Object.keys(changed).length) {
			cancel();
			return;
		}
		busy = true;
		try {
			data.setFields(await setDeviceFields(String(device.id), changed));
			devicesChanged(String(device.id));
			inputs = null;
			toast.success(tf('customfields.values_saved', 'Field values saved.'));
		} catch (err) {
			const key = err instanceof ApiError ? keyOf(err.data) : '';
			const message = err instanceof Error && err.message ? err.message : t('errors.server_error');
			if (key && key in now) errors = { [key]: message };
			else toast.error(message);
		} finally {
			busy = false;
		}
	}

	function keyOf(body: unknown): string {
		return body && typeof body === 'object' && typeof (body as { key?: unknown }).key === 'string'
			? (body as { key: string }).key
			: '';
	}

	const shown = (f: DeviceField) => fieldChoiceLabel(f, formatValue(f, f.value, words));
	const defaultText = (f: DeviceField) => (f.default === null ? '' : formatValue(f, f.default, words));
</script>

<PanelSection
	title={tf('customfields.fields_title', 'Fields')}
	note={inputs ? undefined : tf('customfields.fields_note', 'Fields your admins set up for devices.')}
>
	{#snippet actions()}
		{#if editable && !inputs && data.fields.state === 'ready'}
			<Button size="sm" icon="edit" class="fields-edit" onclick={begin}
				>{tf('customfields.edit_values', 'Change values')}</Button
			>
		{/if}
	{/snippet}
	{#if data.fields.state === 'error' && !fields.length}
		<States kind="error" message={data.fields.error} onretry={() => void data.loadFields()} />
	{:else if data.fields.state !== 'ready' && !fields.length}
		<States kind="loading" />
	{:else if inputs}
		<form
			class="fields-form"
			novalidate
			onsubmit={(e) => {
				e.preventDefault();
				void save();
			}}
		>
			{#each fields as f (f.key)}
				{@const def = !f.stored ? defaultText(f) : ''}
				<Field
					id="dp-field-{f.key}"
					label={fieldLabel(f)}
					hint={[fieldHelp(f), def ? tf('customfields.default_is', 'Default: {value}', { value: def }) : '']
						.filter(Boolean)
						.join(' ')}
					required={f.required}
					error={errors[f.key]}
				>
					{#snippet children(c)}
						<FieldInput
							field={f}
							bind:value={
								() => inputs?.[f.key] ?? '',
								(v) => {
									if (inputs) inputs[f.key] = v;
								}
							}
							limits={LIMITS}
							id={c.id}
							describedby={c.describedby}
							invalid={c.invalid}
							required={c.required}
							disabled={busy || !f.can_edit}
							placeholder={def || undefined}
						/>
					{/snippet}
				</Field>
				{#if f.restricted}<p class="restricted-line">
						<span class="restricted">{tf('customfields.restricted', 'Restricted')}</span>
					</p>{/if}
			{/each}
			<div class="fields-buttons">
				<Button variant="primary" type="submit" {busy}>{t('actions.save')}</Button>
				<Button disabled={busy} onclick={cancel}>{t('actions.cancel')}</Button>
			</div>
		</form>
	{:else}
		<dl class="fields-list">
			{#each fields as f (f.key)}
				{@const text = shown(f)}
				<div class="fields-row">
					<dt>
						<span class="field-name">{fieldLabel(f)}</span>
						{#if f.required}<span class="required-mark" aria-label={tf('customfields.required', 'Required')}
								>*</span
							>{/if}
						{#if f.restricted}<span
								class="restricted"
								title={tf(
									'customfields.restricted_help',
									'Only accounts with the permission to see restricted device fields see this field.'
								)}>{tf('customfields.restricted', 'Restricted')}</span
							>{/if}
						{#if f.help}<span class="field-help">{fieldHelp(f)}</span>{/if}
					</dt>
					<dd>
						{#if !text}
							<span class="muted">{tf('customfields.not_set', 'Not set')}</span>
						{:else if f.type === 'link' && typeof f.value === 'string' && isLink(f.value)}
							<a href={f.value} target="_blank" rel="noopener noreferrer" class="field-link">{text}</a>
						{:else}
							<span class={['field-value', f.type === 'longtext' && 'is-long']}>{text}</span>
						{/if}
						{#if text && !f.stored}<span class="default-mark"
								>{tf('customfields.default_mark', 'Default')}</span
							>{/if}
					</dd>
				</div>
			{/each}
		</dl>
	{/if}
</PanelSection>

<style>
	.fields-list {
		display: flex;
		flex-direction: column;
		margin: 0;
	}
	.fields-row {
		display: grid;
		grid-template-columns: minmax(8rem, 2fr) 3fr;
		gap: var(--space-1) var(--space-4);
		padding: var(--space-2) 0;
		border-top: 1px solid var(--border);
	}
	.fields-row:first-child {
		border-top: 0;
	}
	dt {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0 var(--space-2);
		min-width: 0;
	}
	.field-name {
		font-weight: var(--strong);
		overflow-wrap: anywhere;
	}
	.field-help {
		flex-basis: 100%;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	dd {
		margin: 0;
		min-width: 0;
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0 var(--space-2);
	}
	.field-value,
	.field-link {
		overflow-wrap: anywhere;
	}
	.is-long {
		white-space: pre-wrap;
	}
	.muted,
	.default-mark {
		color: var(--text-muted);
	}
	.default-mark {
		font-size: var(--text-sm);
	}
	.required-mark {
		color: var(--danger-text, var(--danger));
	}
	.restricted {
		display: inline-block;
		padding: 0 var(--space-2);
		border: 1px solid var(--border);
		border-radius: var(--radius);
		color: var(--text-muted);
		font-size: var(--text-xs, var(--text-sm));
		line-height: 1.5;
	}
	.restricted-line {
		margin: calc(-1 * var(--space-2)) 0 0;
	}
	.fields-form {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
	}
	.fields-buttons {
		display: flex;
		gap: var(--space-2);
	}
	@media (max-width: 560px) {
		.fields-row {
			grid-template-columns: 1fr;
		}
	}
</style>
