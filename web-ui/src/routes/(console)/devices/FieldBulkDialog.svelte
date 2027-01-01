<!--
  Set field, for the devices selected in the list: pick a field, then set
  a value or clear it on every selected device at once
  (POST /api/device-fields/bulk). Says afterwards how many changed, how
  many had that value already, and how many were skipped because they are
  outside the field's organization.
-->
<script lang="ts">
	import { bulkSetField, type FieldDef } from '#lib/api/deviceFields.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { fieldChoiceLabel, fieldLabel } from '#lib/devicefields/words.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Textarea from '#lib/ui/Textarea.svelte';
	import { createForm } from '#lib/ui/form.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';

	interface Props {
		/** IDs of the selected devices */
		devices: string[];
		/** The fields whose values the account sees */
		fields: FieldDef[];
		onclose: () => void;
		onsaved: () => void;
	}

	let { devices, fields, onclose, onsaved }: Props = $props();

	const uid = $props.id();
	let key = $state('');
	const field = $derived(fields.find((f) => f.key === key) ?? fields[0]);
	let clear = $state(false);
	let text = $state('');
	let picked = $state<string[]>([]);

	// Another field: no value carried over
	let lastKey = '';
	$effect(() => {
		const k = field?.key ?? '';
		if (k === lastKey) return;
		lastKey = k;
		text =
			field?.type === 'yesno'
				? 'true'
				: field?.type === 'choice' && !field.multiple
					? (field.choices[0]?.label ?? '')
					: '';
		picked = [];
		clear = false;
	});

	/** The value as the server takes it: text, a yes/no, the labels of several choices */
	function valueOf(f: FieldDef): unknown {
		if (clear) return null;
		if (f.type === 'yesno') return text === 'true';
		if (f.type === 'choice' && f.multiple) return picked;
		return text;
	}

	const form = createForm({
		initial: { value: '' },
		validate: () => {
			const f = field;
			if (!f || clear) return {};
			const empty =
				f.type === 'choice' && f.multiple ? picked.length === 0 : f.type !== 'yesno' && !text.trim();
			return { value: empty ? t('customfields.bulk_value_needed') : undefined };
		},
		// A refusal (a value that doesn't fit) shows the server's message in the status line
		submit: async () => {
			const f = field;
			if (!f) return;
			const r = await bulkSetField(devices, f.key, valueOf(f));
			toast.success(
				t('customfields.bulk_done', { changed: r.changed, unchanged: r.unchanged, skipped: r.skipped.length })
			);
			onsaved();
		}
	});

	const fieldOptions = $derived(fields.map((f) => ({ value: f.key, label: fieldLabel(f) })));
	const choiceOptions = $derived(
		(field?.choices ?? []).map((c) => ({
			value: c.label,
			label: field ? fieldChoiceLabel(field, c.label) : c.label
		}))
	);
	const yesNoOptions = $derived([
		{ value: 'true', label: t('common.yes') },
		{ value: 'false', label: t('common.no') }
	]);

	function toggle(label: string, on: boolean) {
		picked = on ? [...picked.filter((x) => x !== label), label] : picked.filter((x) => x !== label);
	}
</script>

<Dialog title={t('customfields.bulk_title', { count: formatNumber(devices.length) })} {onclose}>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		<Field label={t('customfields.list_field')} width="medium">
			{#snippet children(f)}
				<Select {...f} options={fieldOptions} bind:value={() => field?.key ?? '', (v) => (key = v)} />
			{/snippet}
		</Field>
		{#if field}
			<Checkbox
				class="bulk-clear-value"
				label={t('customfields.bulk_clear')}
				disabled={field.required}
				hint={field.required ? t('customfields.bulk_required_hint') : undefined}
				checked={clear}
				onchange={(e) => (clear = (e.currentTarget as HTMLInputElement).checked)}
			/>
			{#if !clear}
				{#if field.type === 'choice' && field.multiple}
					<div class="block" role="group" aria-labelledby="{uid}-choices">
						<span class="label" id="{uid}-choices">{t('customfields.list_value')}</span>
						{#each field.choices as c (c.id)}
							<Checkbox
								label={fieldChoiceLabel(field, c.label)}
								checked={picked.includes(c.label)}
								onchange={(e) => toggle(c.label, (e.currentTarget as HTMLInputElement).checked)}
							/>
						{/each}
						{#if form.errors.value}<p class="error">{form.errors.value}</p>{/if}
					</div>
				{:else}
					<Field
						label={t('customfields.list_value')}
						error={form.errors.value}
						hint={field.help || undefined}
					>
						{#snippet children(f)}
							{#if field.type === 'yesno'}
								<Select {...f} options={yesNoOptions} bind:value={text} />
							{:else if field.type === 'choice'}
								<Select {...f} options={choiceOptions} bind:value={text} />
							{:else if field.type === 'longtext'}
								<Textarea {...f} rows={3} bind:value={text} />
							{:else}
								<Input
									{...f}
									type={field.type === 'number'
										? 'number'
										: field.type === 'date'
											? 'date'
											: field.type === 'link'
												? 'url'
												: 'text'}
									step="any"
									bind:value={text}
								/>
							{/if}
						{/snippet}
					</Field>
				{/if}
			{/if}
		{/if}
		<FormStatus status={form.status} />
	</form>
	{#snippet footer()}
		<Button onclick={onclose}>{t('actions.cancel')}</Button>
		<Button variant="primary" type="submit" form={form.id} busy={form.busy}
			>{t('customfields.bulk_apply')}</Button
		>
	{/snippet}
</Dialog>

<style>
	.block {
		display: flex;
		flex-direction: column;
		gap: var(--space-1);
		margin-bottom: var(--space-4);
	}
	.label {
		font-weight: var(--strong);
	}
	.error {
		margin: 0;
		color: var(--danger);
		font-size: var(--text-sm);
	}
	:global(.bulk-clear-value) {
		margin-bottom: var(--space-4);
	}
</style>
