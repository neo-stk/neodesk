<!--
  "Fields" in the toolbar, next to Tags: a popup that narrows the list to
  devices whose device field values meet every condition. It lists the
  conditions (each with a remove button) and adds one: a field, how to
  compare (text contains or is, a number or date range, yes/no, a choice,
  empty, not empty) and the value. The button says how many are on.
  The conditions are key:op:value as the server reads them
  (lib/devices/fields.ts); the page keeps them in the address.
  Same popup behaviour as the tag filter and the column chooser.
-->
<script lang="ts">
	import { tick } from 'svelte';
	import type { FieldDef } from '#lib/api/deviceFieldList.ts';
	import { checkCondition, parseYesNo, type FieldCondition, type FieldOp } from '#lib/devices/fields.ts';
	import { fieldChoiceLabel, fieldLabel } from '#lib/devicefields/words.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Icon from '#lib/ui/Icon.svelte';
	import IconButton from '#lib/ui/IconButton.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Select from '#lib/ui/Select.svelte';
	import { openPopup } from '#lib/ui/popups.svelte.ts';

	interface Props {
		/** The fields whose values the account sees */
		fields: FieldDef[];
		conditions: FieldCondition[];
		onchange: (conditions: FieldCondition[]) => void;
	}

	let { fields, conditions, onchange }: Props = $props();

	const popupId = $props.id();
	let open = $state(false);
	let anchor = $state<HTMLElement | null>(null);
	let button = $state<HTMLElement | null>(null);
	let popup = $state<HTMLElement | null>(null);
	let release: (() => void) | null = null;

	/** What the add form compares: an operator, or a range (min and max) on numbers and dates */
	type Pick = FieldOp | 'range';

	let key = $state('');
	let pick = $state<Pick>('contains');
	let value = $state('');
	let low = $state('');
	let high = $state('');

	const field = $derived(fields.find((f) => f.key === key) ?? fields[0]);
	const isText = (f: FieldDef) => f.type === 'text' || f.type === 'longtext' || f.type === 'link';

	function picksFor(f: FieldDef | undefined): Pick[] {
		if (!f) return [];
		if (isText(f)) return ['contains', 'eq', 'empty', 'notempty'];
		if (f.type === 'number' || f.type === 'date') return ['range', 'eq', 'empty', 'notempty'];
		return ['eq', 'empty', 'notempty'];
	}

	const picks = $derived(picksFor(field));
	// Another field: its first way to compare, and no value carried over
	let lastKey = '';
	$effect(() => {
		const k = field?.key ?? '';
		if (k === lastKey) return;
		lastKey = k;
		pick = picksFor(field)[0] ?? 'eq';
		value = field?.type === 'yesno' ? 'yes' : field?.type === 'choice' ? (field.choices[0]?.label ?? '') : '';
		low = '';
		high = '';
	});

	const pickLabel = (p: Pick) =>
		({
			range: t('customfields.op_between'),
			contains: t('customfields.op_contains'),
			eq: t('customfields.op_eq'),
			min: t('customfields.op_min'),
			max: t('customfields.op_max'),
			empty: t('customfields.op_empty'),
			notempty: t('customfields.op_notempty')
		})[p];

	/** The conditions the add form makes now; null while it is incomplete or a value doesn't fit */
	const draft = $derived.by((): FieldCondition[] | null => {
		if (!field) return null;
		let out: FieldCondition[];
		if (pick === 'range') {
			out = [];
			if (low.trim()) out.push({ key: field.key, op: 'min', value: low.trim() });
			if (high.trim()) out.push({ key: field.key, op: 'max', value: high.trim() });
			if (!out.length) return null;
		} else if (pick === 'empty' || pick === 'notempty') {
			out = [{ key: field.key, op: pick, value: '' }];
		} else {
			if (!value.trim()) return null;
			out = [{ key: field.key, op: pick, value: value.trim() }];
		}
		return out.every((c) => checkCondition(c, fields)) ? out : null;
	});

	function add() {
		if (!draft) return;
		const text = (c: FieldCondition) => `${c.key}:${c.op}:${c.value}`;
		const have = new Set(conditions.map(text));
		onchange([...conditions, ...draft.filter((c) => !have.has(text(c)))]);
		value = field?.type === 'yesno' || field?.type === 'choice' ? value : '';
		low = '';
		high = '';
	}

	function remove(i: number) {
		onchange(conditions.filter((_, j) => j !== i));
		void tick().then(() => popup?.querySelector<HTMLElement>('.cond-remove, select')?.focus());
	}

	/** A condition in words: "Seats at least 10", "Managed is Yes", "Customer is empty" */
	function describe(c: FieldCondition): string {
		const f = fields.find((x) => x.key === c.key);
		let value = c.value.trim();
		if (f?.type === 'yesno') value = parseYesNo(value) ? t('common.yes') : t('common.no');
		else if (f) value = fieldChoiceLabel(f, value);
		const vars = { field: f ? fieldLabel(f) : c.key, value };
		return {
			contains: t('customfields.cond_contains', vars),
			eq: t('customfields.cond_eq', vars),
			min: t('customfields.cond_min', vars),
			max: t('customfields.cond_max', vars),
			empty: t('customfields.cond_empty', vars),
			notempty: t('customfields.cond_notempty', vars)
		}[c.op];
	}

	function close(focusButton = false) {
		if (!open) return;
		open = false;
		release?.();
		release = null;
		if (focusButton) button?.focus();
	}

	async function show() {
		release = openPopup(() => close());
		open = true;
		await tick();
		popup?.querySelector<HTMLElement>('select, input, button')?.focus();
	}

	$effect(() => {
		if (!open) return;
		const onKey = (e: KeyboardEvent) => {
			if (e.key !== 'Escape') return;
			e.preventDefault();
			close(true);
		};
		const onDown = (e: PointerEvent) => {
			if (anchor && e.target instanceof Node && !anchor.contains(e.target)) close();
		};
		const onFocus = (e: FocusEvent) => {
			const to = e.target;
			if (anchor && to instanceof Node && !anchor.contains(to) && !to.contains(anchor)) close();
		};
		document.addEventListener('keydown', onKey);
		document.addEventListener('pointerdown', onDown, true);
		document.addEventListener('focusin', onFocus);
		return () => {
			document.removeEventListener('keydown', onKey);
			document.removeEventListener('pointerdown', onDown, true);
			document.removeEventListener('focusin', onFocus);
		};
	});

	$effect(() => () => release?.());

	const fieldOptions = $derived(fields.map((f) => ({ value: f.key, label: fieldLabel(f) })));
	const pickOptions = $derived(picks.map((p) => ({ value: p, label: pickLabel(p) })));
	const yesNoOptions = $derived([
		{ value: 'yes', label: t('common.yes') },
		{ value: 'no', label: t('common.no') }
	]);
	const choiceOptions = $derived(
		(field?.choices ?? []).map((c) => ({
			value: c.label,
			label: field ? fieldChoiceLabel(field, c.label) : c.label
		}))
	);
	const inputType = $derived(field?.type === 'number' ? 'number' : field?.type === 'date' ? 'date' : 'text');
</script>

<div class="menu-anchor field-filter" bind:this={anchor}>
	<Button
		bind:element={button}
		class={conditions.length > 0 ? 'toolbar-menu-btn is-on' : 'toolbar-menu-btn'}
		aria-expanded={open}
		aria-controls={popupId}
		onclick={() => (open ? close() : void show())}
	>
		<!-- One span: the button spaces its children apart, the count belongs to the word -->
		<span
			>{t('customfields.list_filter_button')}{#if conditions.length}: {conditions.length}{/if}</span
		><Icon name="expand_more" class="btn-caret" />
	</Button>
	<div
		bind:this={popup}
		id={popupId}
		class="menu menu-end"
		role="group"
		aria-label={t('customfields.list_filter_label')}
		hidden={!open}
	>
		<p class="note">{t('customfields.list_filter_note')}</p>
		{#if conditions.length}
			<ul class="conds">
				{#each conditions as c, i (`${c.key}:${c.op}:${c.value}`)}
					<li>
						<span class="cond-text">{describe(c)}</span>
						<IconButton
							class="cond-remove"
							icon="close"
							label={t('customfields.list_remove_filter', { name: describe(c) })}
							onclick={() => remove(i)}
						/>
					</li>
				{/each}
			</ul>
		{/if}
		<form
			class="add"
			onsubmit={(e) => {
				e.preventDefault();
				add();
			}}
		>
			<label class="row">
				<span class="row-label">{t('customfields.list_field')}</span>
				<Select small options={fieldOptions} bind:value={() => field?.key ?? '', (v) => (key = v)} />
			</label>
			<label class="row">
				<span class="row-label">{t('customfields.list_compare')}</span>
				<Select small options={pickOptions} bind:value={pick} />
			</label>
			{#if pick === 'range'}
				<div class="range">
					<label class="row">
						<span class="row-label">{t('customfields.list_from')}</span>
						<Input small type={inputType} step="any" bind:value={low} />
					</label>
					<label class="row">
						<span class="row-label">{t('customfields.list_to')}</span>
						<Input small type={inputType} step="any" bind:value={high} />
					</label>
				</div>
			{:else if pick !== 'empty' && pick !== 'notempty'}
				<label class="row">
					<span class="row-label">{t('customfields.list_value')}</span>
					{#if field?.type === 'yesno'}
						<Select small options={yesNoOptions} bind:value />
					{:else if field?.type === 'choice'}
						<Select small options={choiceOptions} bind:value />
					{:else}
						<Input small type={inputType} step="any" bind:value />
					{/if}
				</label>
			{/if}
			<div class="actions">
				{#if conditions.length}
					<Button size="sm" variant="ghost" onclick={() => onchange([])}
						>{t('customfields.list_clear_filters')}</Button
					>
				{/if}
				<Button size="sm" variant="primary" type="submit" disabled={!draft}
					>{t('customfields.list_add_filter')}</Button
				>
			</div>
		</form>
	</div>
</div>

<style>
	.field-filter {
		position: relative;
		display: inline-flex;
		vertical-align: middle;
	}
	.field-filter :global(.btn-caret) {
		margin-inline-end: -4px;
		font-size: 18px;
	}
	.field-filter > :global(.toolbar-menu-btn.is-on) {
		color: var(--accent);
	}
	.menu {
		position: absolute;
		top: calc(100% + var(--space-1));
		inset-inline-end: 0;
		z-index: var(--layer-menu);
		box-sizing: border-box;
		width: min(320px, calc(100vw - 2 * var(--space-4)));
		padding: var(--space-2) 0;
		border: 1px solid var(--float-line);
		border-radius: var(--float-radius);
		background: var(--bg-float);
		color: var(--text);
	}
	.menu[hidden] {
		display: none;
	}
	.note {
		margin: 0;
		padding: 0 var(--space-3) var(--space-2);
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.conds {
		margin: 0 0 var(--space-2);
		padding: 0;
		list-style: none;
		border-bottom: 1px solid var(--rule);
	}
	.conds li {
		display: flex;
		align-items: center;
		gap: var(--space-2);
		padding: var(--space-1) var(--space-2) var(--space-1) var(--space-3);
	}
	.cond-text {
		flex: 1;
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.add {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
		padding: 0 var(--space-3);
	}
	.row {
		display: flex;
		flex-direction: column;
		gap: 2px;
		min-width: 0;
	}
	.row-label {
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.range {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: var(--space-2);
	}
	.actions {
		display: flex;
		justify-content: flex-end;
		gap: var(--space-2);
		padding-top: var(--space-1);
	}
</style>
