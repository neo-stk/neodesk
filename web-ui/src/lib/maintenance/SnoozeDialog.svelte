<!--
  Pause an alert rule, mute it for one device, or turn it off: one
  question (rule-snooze.ts snoozeQuestion) with the choices 1 hour,
  4 hours, until tomorrow 08:00 and a date you pick; the date field shows
  for the last one only. Turning a rule off offers "Turn off for good" on
  the start side of the footer. The answer goes to `onanswer`; the page
  closes the dialog and does the call.
-->
<script lang="ts">
	import { wallClockText } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import ChoiceList from '#lib/ui/ChoiceList.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import ShowWhen from '#lib/ui/ShowWhen.svelte';
	import { snoozeAnswer, type SnoozeAnswer, type SnoozeQuestion } from './rule-snooze.ts';
	import type { SnoozeChoice } from './snooze.ts';

	let {
		question,
		onanswer,
		onclose
	}: {
		question: SnoozeQuestion;
		onanswer: (answer: SnoozeAnswer) => void;
		onclose: () => void;
	} = $props();

	const uid = $props.id();
	const customId = `${uid}-custom`;
	let choice = $state<SnoozeChoice>('1h');
	let custom = $state('');
	let error = $state('');
	const min = wallClockText(Date.now());

	const choices = $derived(
		question.choices.map((c) => (c.value === 'custom' ? { ...c, controls: customId } : c))
	);

	function submit(e: SubmitEvent) {
		e.preventDefault();
		const answer = snoozeAnswer(choice, new Date(), custom);
		if (!answer) {
			error = t('maintenance.rule_snooze_pick_future');
			return;
		}
		onanswer(answer);
	}
</script>

<Dialog title={question.title} message={question.message} {onclose}>
	<form id="{uid}-form" class="snooze-form" onsubmit={submit} novalidate>
		<ChoiceList {choices} label={question.title} bind:value={choice} onchange={() => (error = '')} />
		<ShowWhen id={customId} when={choice === 'custom'}>
			<Field label={t('maintenance.rule_snooze_until')} {error} width="medium">
				{#snippet children(f)}
					<Input {...f} type="datetime-local" {min} bind:value={custom} oninput={() => (error = '')} />
				{/snippet}
			</Field>
		</ShowWhen>
	</form>
	{#snippet footer()}
		{#if question.offLabel}
			<Button class="modal-footer-start" onclick={() => onanswer('off')}>{question.offLabel}</Button>
		{/if}
		<Button onclick={onclose}>{t('actions.cancel')}</Button>
		<Button variant="primary" type="submit" form="{uid}-form">{question.confirmLabel}</Button>
	{/snippet}
</Dialog>

<style>
	.snooze-form {
		display: flex;
		flex-direction: column;
		gap: var(--space-4);
	}
	.snooze-form :global(.form-group) {
		margin: 0;
	}
</style>
