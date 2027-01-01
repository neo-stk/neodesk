<!--
  Create or change a maintenance window: name, the devices (targets as a
  fleet task takes them: device IDs, group names, tag:, site:, org:, or
  all), when it runs (a new one can start now for some minutes; otherwise
  once from a start to an end, every week on some days from a time for a
  length, or on a cron expression for a length), the time zone those
  times are read in (the server's by default), the grace time and a note.

  A fleet task's window ends with its task: its times are not offered.
  Refusals go on the field and in the status line.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { createWindow, updateWindow, type MaintenanceWindow } from '#lib/api/maintenance.ts';
	import { timeZones } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import {
		DAYS,
		dayName,
		MAX_GRACE,
		MAX_MINUTES,
		MAX_NAME,
		MAX_NOTE,
		refusalText,
		windowBody,
		windowValues,
		type WindowKind,
		type WindowValues
	} from '#lib/maintenance/model.ts';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import Textarea from '#lib/ui/Textarea.svelte';
	import ChoiceSegments from '#lib/ui/settings/ChoiceSegments.svelte';
	import { createForm, FormError, type FieldErrors } from '#lib/ui/form.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';

	let {
		window: win,
		serverZone,
		onclose,
		onsaved
	}: {
		/** null: a new window */
		window: MaintenanceWindow | null;
		serverZone: string;
		onclose: () => void;
		onsaved: () => void;
	} = $props();

	const uid = $props.id();
	const fleetTask = untrack(() => win?.source === 'fleet_task');

	/** Time zones the browser knows, offered while typing */
	const zones: string[] = timeZones().map((z) => z.value);

	const message = (field: string, reason: string) => t(`maintenance.err_${field}_${reason}`);

	const form = createForm<WindowValues>({
		initial: untrack(() => windowValues(win, serverZone)),
		validate: (v) => {
			const check = windowBody(v, { serverZone, keepTimes: fleetTask });
			if (check.ok) return null;
			return { [check.field]: message(check.field, check.reason) } as FieldErrors<WindowValues>;
		},
		submit: async (v) => {
			const check = windowBody(v, { serverZone, keepTimes: fleetTask });
			if (!check.ok) throw new FormError(message(check.field, check.reason), check.field);
			try {
				if (win) await updateWindow(win.id, check.body);
				else await createWindow(check.body);
			} catch (err) {
				throw new FormError(refusalText(err, t, t('maintenance.save_failed')));
			}
			toast.success(t('maintenance.saved_toast', { name: check.body.name ?? '' }));
			onsaved();
		}
	});

	const kindOptions = $derived(
		[
			...(win ? [] : [{ value: 'now', label: t('maintenance.kind_now') }]),
			{ value: 'once', label: t('maintenance.kind_once') },
			{ value: 'weekly', label: t('maintenance.kind_weekly') },
			{ value: 'cron', label: t('maintenance.kind_cron') }
		].map((o) => ({ ...o, controls: `${uid}-when` }))
	);
	const kind = $derived(form.values.kind);

	function toggleDay(day: string, on: boolean) {
		const days = form.values.days.filter((d) => d !== day);
		form.values.days = on ? [...days, day] : days;
	}
</script>

{#snippet minutes(f: object, field: 'duration_minutes' | 'grace_minutes', min: number, max: number)}
	<span class="value-row">
		<Input
			{...f}
			type="number"
			width="short"
			{min}
			{max}
			inputmode="numeric"
			bind:value={form.values[field]}
		/>
		<span class="unit">{t('maintenance.minutes_unit')}</span>
	</span>
{/snippet}

<Sheet
	title={win ? t('maintenance.edit_window') : t('maintenance.new_window')}
	subtitle={t('maintenance.sheet_desc')}
	status={form.status.message}
	statusTone={form.status.state === 'error' ? 'error' : 'neutral'}
	class="maintenance-sheet"
	{onclose}
>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		<Field label={t('maintenance.name')} error={form.errors.name} width="host" required>
			{#snippet children(f)}
				<Input {...f} maxlength={MAX_NAME} autocomplete="off" bind:value={form.values.name} />
			{/snippet}
		</Field>
		<Field
			label={t('maintenance.scope')}
			hint={t('maintenance.scope_hint')}
			error={form.errors.scope}
			required
		>
			{#snippet children(f)}
				<Textarea
					{...f}
					class="mono"
					rows={3}
					autocomplete="off"
					spellcheck={false}
					bind:value={form.values.scope}
				/>
			{/snippet}
		</Field>
		<FormSection title={t('maintenance.section_when')}>
			{#if fleetTask}
				<Notice message={t('maintenance.fleet_task_times')} />
			{:else}
				<div class="group">
					<p class="group-label" id="{uid}-kind-label">{t('maintenance.kind_label')}</p>
					<ChoiceSegments
						id="{uid}-kind"
						labelledby="{uid}-kind-label"
						options={kindOptions}
						value={kind}
						onchange={(v) => (form.values.kind = v as WindowKind)}
					/>
				</div>
				<div class="when" id="{uid}-when">
					{#if kind === 'now'}
						<Field
							label={t('maintenance.length')}
							hint={t('maintenance.length_hint')}
							error={form.errors.minutes}
						>
							{#snippet children(f)}{@render minutes(f, 'duration_minutes', 1, MAX_MINUTES)}{/snippet}
						</Field>
					{:else if kind === 'once'}
						<div class="pair">
							<Field label={t('maintenance.start')} error={form.errors.start}>
								{#snippet children(f)}
									<Input {...f} type="datetime-local" bind:value={form.values.start} />
								{/snippet}
							</Field>
							<Field label={t('maintenance.end')} error={form.errors.end}>
								{#snippet children(f)}
									<Input {...f} type="datetime-local" bind:value={form.values.end} />
								{/snippet}
							</Field>
						</div>
					{:else}
						{#if kind === 'weekly'}
							<fieldset class="days" aria-describedby={form.errors.days ? `${uid}-days-error` : undefined}>
								<legend class="group-label">{t('maintenance.days')}</legend>
								<div class="day-row">
									{#each DAYS as day (day)}
										<Checkbox
											inline
											label={dayName(day)}
											checked={form.values.days.includes(day)}
											onchange={(e) => toggleDay(day, e.currentTarget.checked)}
										/>
									{/each}
								</div>
								{#if form.errors.days}<p class="form-error" id="{uid}-days-error">{form.errors.days}</p>{/if}
							</fieldset>
							<Field
								label={t('maintenance.start_time')}
								hint={t('maintenance.start_time_hint')}
								error={form.errors.start_time}
							>
								{#snippet children(f)}
									<!-- Text, not type=time: the browser would show a 12-hour clock in some locales -->
									<Input
										{...f}
										width="short"
										inputmode="numeric"
										autocomplete="off"
										placeholder="22:30"
										bind:value={form.values.start_time}
									/>
								{/snippet}
							</Field>
						{:else}
							<Field label={t('maintenance.cron')} hint={t('maintenance.cron_hint')} error={form.errors.cron}>
								{#snippet children(f)}
									<Input
										{...f}
										class="mono"
										width="medium"
										autocomplete="off"
										spellcheck={false}
										bind:value={form.values.cron}
									/>
								{/snippet}
							</Field>
						{/if}
						<Field
							label={t('maintenance.length')}
							hint={t('maintenance.length_hint')}
							error={form.errors.duration_minutes}
						>
							{#snippet children(f)}
								<span class="value-row">
									<Input
										{...f}
										type="number"
										width="short"
										min={1}
										max={MAX_MINUTES}
										inputmode="numeric"
										bind:value={form.values.duration_minutes}
									/>
									<span class="unit">{t('maintenance.minutes_unit')}</span>
								</span>
							{/snippet}
						</Field>
					{/if}
				</div>
				{#if kind !== 'now'}
					<Field
						label={t('maintenance.time_zone')}
						hint={t('maintenance.time_zone_hint', { zone: serverZone })}
						error={form.errors.time_zone}
						width="medium"
					>
						{#snippet children(f)}
							<Input
								{...f}
								list="{uid}-zones"
								autocomplete="off"
								spellcheck={false}
								bind:value={form.values.time_zone}
							/>
							<datalist id="{uid}-zones">
								{#each zones as z (z)}<option value={z}></option>{/each}
							</datalist>
						{/snippet}
					</Field>
				{/if}
			{/if}
			<Field
				label={t('maintenance.grace')}
				hint={t('maintenance.grace_hint')}
				error={form.errors.grace_minutes}
			>
				{#snippet children(f)}{@render minutes(f, 'grace_minutes', 0, MAX_GRACE)}{/snippet}
			</Field>
		</FormSection>
		<Field label={t('maintenance.note_label')} hint={t('maintenance.note_hint')} error={form.errors.note}>
			{#snippet children(f)}
				<Textarea {...f} rows={2} maxlength={MAX_NOTE} bind:value={form.values.note} />
			{/snippet}
		</Field>
	</form>
	{#snippet footer()}
		<Button class="sheet-footer-start" onclick={onclose}>{t('actions.cancel')}</Button>
		<Button variant="primary" type="submit" form={form.id} busy={form.busy}
			>{win ? t('actions.save') : t('maintenance.create')}</Button
		>
	{/snippet}
</Sheet>

<style>
	form :global(.form-input.mono) {
		font-family: var(--mono);
	}
	/* The fields of the schedule keep the section's one gap, as FormSection does */
	.when {
		display: flex;
		flex-direction: column;
		gap: var(--space-4);
	}
	.when > :global(.form-group),
	.pair > :global(.form-group) {
		margin: 0;
	}
	.group-label {
		margin: 0 0 var(--space-1);
		padding: 0;
		font-weight: var(--strong);
	}
	/* Start and end side by side; on a narrow sheet one under the other with the section's gap */
	.pair {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-4);
	}
	.days {
		margin: 0;
		padding: 0;
		border: 0;
		min-width: 0;
	}
	.day-row {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-1) var(--space-3);
	}
	.form-error {
		margin: var(--space-1) 0 0;
		color: var(--danger);
		font-size: var(--text-sm);
	}
	.value-row {
		display: flex;
		align-items: center;
		gap: var(--space-2);
	}
	.unit {
		color: var(--text-muted);
	}
</style>
