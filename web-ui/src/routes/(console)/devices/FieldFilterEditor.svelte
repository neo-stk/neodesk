<!--
  The conditions of a field group: one row per condition with the field,
  the operator and the value, and buttons to add and remove rows. A device
  joins when it meets every condition. Offers the fields the account sees
  (GET /api/device-fields); fields of several organizations with one key
  are one choice. Choice and yes/no fields pick their value from a list.
-->
<script lang="ts">
	import type { FieldDef } from '#lib/api/deviceFields.ts';
	import { operatorsFor, takesValue, type Condition } from '#lib/devicefields/conditions.ts';
	import { fieldLabel } from '#lib/devicefields/words.ts';
	import { MAX_CONDITIONS } from '#lib/devices/fields.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Select from '#lib/ui/Select.svelte';

	interface Props {
		fields: readonly FieldDef[];
		conditions: Condition[];
		disabled?: boolean;
		describedby?: string;
	}

	let { fields, conditions = $bindable(), disabled = false, describedby }: Props = $props();

	/** One field per key, in the order of the list */
	const byKey = $derived.by(() => {
		const out: FieldDef[] = [];
		for (const f of fields) if (!out.some((o) => o.key === f.key)) out.push(f);
		return out;
	});
	const fieldOptions = $derived(byKey.map((f) => ({ value: f.key, label: fieldLabel(f) || f.key })));

	function fieldOf(key: string): FieldDef | undefined {
		return byKey.find((f) => f.key === key);
	}

	function opOptions(key: string) {
		return operatorsFor(fieldOf(key)?.type ?? 'text').map((op) => ({
			value: op,
			label: t(`customfields.op_${op}`)
		}));
	}

	function valueOptions(f: FieldDef) {
		if (f.type === 'yesno')
			return [
				{ value: 'yes', label: t('common.yes') },
				{ value: 'no', label: t('common.no') }
			];
		return f.choices.map((c) => ({ value: c.label ?? '', label: c.label ?? '' }));
	}

	function setField(i: number, key: string) {
		const ops = operatorsFor(fieldOf(key)?.type ?? 'text');
		const c = conditions[i];
		if (!c) return;
		const op = (ops.includes(c.op as never) ? c.op : ops[0]) ?? 'eq';
		const f = fieldOf(key);
		const value = f && (f.type === 'choice' || f.type === 'yesno') ? (valueOptions(f)[0]?.value ?? '') : '';
		conditions[i] = { key, op, value };
	}

	function add() {
		const first = byKey[0];
		if (!first) return;
		conditions.push({ key: '', op: 'eq', value: '' });
		setField(conditions.length - 1, first.key);
	}

	function remove(i: number) {
		conditions.splice(i, 1);
	}

	function inputType(type: string): string {
		if (type === 'number') return 'number';
		if (type === 'date') return 'date';
		return 'text';
	}
</script>

<ul class="conditions" aria-describedby={describedby}>
	{#each conditions as c, i (i)}
		{@const f = fieldOf(c.key)}
		<li class="condition">
			<Select
				aria-label={t('customfields.group_condition_field')}
				options={f ? fieldOptions : [{ value: c.key, label: c.key }, ...fieldOptions]}
				value={c.key}
				{disabled}
				onchange={(e) => setField(i, (e.currentTarget as HTMLSelectElement).value)}
			/>
			<Select
				aria-label={t('customfields.group_condition_op')}
				options={opOptions(c.key)}
				bind:value={c.op}
				{disabled}
			/>
			{#if takesValue(c.op)}
				{#if f && (f.type === 'choice' || f.type === 'yesno')}
					<Select
						aria-label={t('customfields.group_condition_value')}
						options={valueOptions(f)}
						bind:value={c.value}
						{disabled}
					/>
				{:else}
					<Input
						aria-label={t('customfields.group_condition_value')}
						type={inputType(f?.type ?? 'text')}
						autocomplete="off"
						bind:value={c.value}
						{disabled}
					/>
				{/if}
			{:else}
				<span class="no-value"></span>
			{/if}
			{#if !disabled}
				<Button size="sm" onclick={() => remove(i)}>{t('customfields.group_remove_condition')}</Button>
			{/if}
		</li>
	{/each}
</ul>
{#if !disabled}
	<div>
		<Button
			flush
			size="sm"
			icon="add"
			onclick={add}
			disabled={!byKey.length || conditions.length >= MAX_CONDITIONS}
		>
			{t('customfields.group_add_condition')}
		</Button>
	</div>
{/if}

<style>
	.conditions {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.conditions:empty {
		display: none;
	}
	.condition {
		display: grid;
		grid-template-columns: minmax(0, 1.2fr) minmax(0, 1fr) minmax(0, 1.2fr) auto;
		gap: var(--space-2);
		align-items: center;
	}
	@media (max-width: 40rem) {
		.condition {
			grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
		}
	}
</style>
