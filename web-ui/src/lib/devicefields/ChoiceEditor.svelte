<!--
  The list of a choice field in the field editor: one row per value with
  its name, Move up, Move down and Remove; Add puts an empty row at the end
  and moves the focus there. A value that exists keeps its id when it is
  renamed, so the new name shows on every device that has it. The problem
  of a row (empty, too long, twice) shows under the list and marks the row.
-->
<script lang="ts">
	import { tick } from 'svelte';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import IconButton from '#lib/ui/IconButton.svelte';
	import Input from '#lib/ui/Input.svelte';
	import { ICONS } from '#lib/util/icons.ts';
	import { newChoiceKey, type ChoiceDraft, type Limits } from './model.ts';

	interface Props {
		id: string;
		choices: ChoiceDraft[];
		limits: Pick<Limits, 'label' | 'choices'>;
		error?: string | undefined;
		/** The row the error is about; -1 or missing for the whole list */
		errorIndex?: number | undefined;
		describedby?: string | undefined;
	}

	let { id, choices = $bindable(), limits, error, errorIndex = -1, describedby }: Props = $props();

	async function add() {
		choices = [...choices, { k: newChoiceKey(), id: 0, label: '' }];
		await tick();
		document.getElementById(`${id}-${choices.length - 1}`)?.focus();
	}

	async function move(i: number, delta: number) {
		const to = i + delta;
		if (to < 0 || to >= choices.length) return;
		const next = [...choices];
		const [one] = next.splice(i, 1);
		if (one) next.splice(to, 0, one);
		choices = next;
		await tick();
		// The focus stays on the button that moved the row, unless it is gone at the end of the list
		const btn = document.querySelector<HTMLButtonElement>(
			`#${id} [data-row="${to}"] .${delta < 0 ? 'choice-up' : 'choice-down'}`
		);
		if (btn && !btn.disabled) btn.focus();
		else document.getElementById(`${id}-${to}`)?.focus();
	}

	async function remove(i: number) {
		choices = choices.filter((_, n) => n !== i);
		await tick();
		document.getElementById(`${id}-${Math.min(i, choices.length - 1)}`)?.focus();
	}
</script>

<div class="choice-editor" {id} role="group" aria-describedby={describedby}>
	{#if choices.length}
		<ol class="choice-rows">
			{#each choices as c, i (c.k)}
				{@const name = c.label.trim() || tf('customfields.choice_n', 'Value {n}', { n: formatNumber(i + 1) })}
				<li class="choice-row" data-row={i}>
					<Input
						id="{id}-{i}"
						aria-label={tf('customfields.choice_n', 'Value {n}', { n: formatNumber(i + 1) })}
						maxlength={limits.label}
						autocomplete="off"
						invalid={!!error && errorIndex === i}
						bind:value={c.label}
					/>
					<IconButton
						class="choice-up"
						icon="expand_less"
						label={tf('customfields.move_up', 'Move up: {name}', { name })}
						disabled={i === 0}
						onclick={() => void move(i, -1)}
					/>
					<IconButton
						class="choice-down"
						icon="expand_more"
						label={tf('customfields.move_down', 'Move down: {name}', { name })}
						disabled={i === choices.length - 1}
						onclick={() => void move(i, 1)}
					/>
					<IconButton
						class="choice-remove"
						icon={ICONS.delete}
						label={tf('customfields.remove', 'Remove: {name}', { name })}
						onclick={() => void remove(i)}
					/>
				</li>
			{/each}
		</ol>
	{/if}
	{#if error}<p class="choice-error" role="alert">{error}</p>{/if}
	<div class="choice-add">
		<Button
			flush
			size="sm"
			icon={ICONS.add}
			disabled={choices.length >= limits.choices}
			onclick={() => void add()}>{tf('customfields.add_choice', 'Add a value')}</Button
		>
		<span class="choice-count"
			>{tf('customfields.choice_count', '{count} of at most {max} values', {
				count: formatNumber(choices.length),
				max: formatNumber(limits.choices)
			})}</span
		>
	</div>
</div>

<style>
	.choice-editor {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
	}
	.choice-rows {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.choice-row {
		display: grid;
		grid-template-columns: minmax(0, 1fr) auto auto auto;
		gap: var(--space-1);
		align-items: center;
	}
	.choice-error {
		margin: 0;
		color: var(--danger-text, var(--danger));
		font-size: var(--text-sm);
	}
	.choice-add {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2) var(--space-3);
	}
	.choice-count {
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
</style>
