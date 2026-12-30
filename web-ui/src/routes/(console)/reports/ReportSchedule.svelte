<!--
  The schedule of a saved report: the console mails the report to a list
  of people every day, week or month, each mail with the report of the
  period that just ended. Shown to the roles that save and delete reports
  (the server's role check). While the console can't send mail the form is
  left out and a hint says what is missing. The schedule runs as the
  account that saved it last, so the recipients get what that account may
  see; the server turns it off when that account is disabled or may no
  longer read reports, and the form says so. For a report that lists
  devices the schedule keeps its device field columns and grouping; a run
  leaves out a field its owner no longer sees.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import {
		deleteReportSchedule,
		getReportSchedule,
		listReportFields,
		listScheduleRecipients,
		saveReportSchedule,
		sendReportNow,
		type RecipientAccount,
		type ReportFields,
		type ScheduleInfo
	} from '#lib/api/reports.ts';
	import { formatDateTime, formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import {
		SCHEDULE_FREQUENCIES,
		scheduleAddressProblem,
		scheduleBody,
		scheduleErrors,
		schedulePeriodText,
		scheduleStoppedText,
		scheduleValues,
		weekdayOptions,
		type ScheduleValues
	} from '#lib/people/reports.ts';
	import { can, session } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Select from '#lib/ui/Select.svelte';
	import States from '#lib/ui/States.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import ListEditor from '#lib/ui/settings/ListEditor.svelte';
	import RecordPicker from '#lib/ui/settings/RecordPicker.svelte';
	import { ICONS } from '#lib/util/icons.ts';
	import ReportFieldPicker from './ReportFieldPicker.svelte';

	interface Props {
		/** The saved report's id and name */
		reportId: string;
		name: string;
		/** The saved report's type: the reports that list devices take device fields */
		type?: string;
		/** The device fields a new schedule starts with: those the saved report was made with */
		fieldDefaults?: { fields: string[]; groupBy: string };
		/** A schedule was saved or removed: the list of saved reports shows it */
		onchange?: () => void;
	}

	let { reportId, name, type = '', fieldDefaults = { fields: [], groupBy: '' }, onchange }: Props = $props();
	const uid = $props.id();

	let info = $state.raw<ScheduleInfo | null>(null);
	let accounts = $state.raw<RecipientAccount[]>([]);
	let fieldInfo = $state.raw<ReportFields | null>(null);
	let loadError = $state('');
	let v = $state<ScheduleValues>(scheduleValues(null));
	/** Errors show once a save was tried */
	let tried = $state(false);
	let busy = $state<'save' | 'send' | 'remove' | null>(null);
	let status = $state<{ message: string; tone: 'neutral' | 'ok' | 'error' }>({
		message: '',
		tone: 'neutral'
	});

	function words(err: unknown): string {
		return err instanceof Error ? err.message : '';
	}

	function apply(next: ScheduleInfo) {
		info = next;
		v = scheduleValues(next.schedule, fieldDefaults);
		tried = false;
	}

	async function load(id: string) {
		loadError = '';
		info = null;
		status = { message: '', tone: 'neutral' };
		try {
			const [next, list, fields] = await Promise.all([
				getReportSchedule(id),
				listScheduleRecipients(),
				// the schedule works without fields: their picker stays hidden
				listReportFields().catch(() => null)
			]);
			if (id !== reportId) return;
			accounts = list;
			fieldInfo = fields;
			apply(next);
		} catch (err) {
			if (id === reportId) loadError = t('reports.schedule_load_failed', { error: words(err) });
		}
	}

	$effect(() => {
		const id = reportId;
		untrack(() => void load(id));
	});

	const stored = $derived(info?.schedule ?? null);
	const errors = $derived(tried ? scheduleErrors(v, t) : {});
	const zone = $derived(info?.next.time_zone ?? '');
	const frequencyOptions = $derived(
		SCHEDULE_FREQUENCIES.map((value) => ({ value: value as string, label: t(`reports.schedule_${value}`) }))
	);
	const weekdays = $derived(weekdayOptions());
	const days = Array.from({ length: 31 }, (_, i) => ({ value: i + 1, label: String(i + 1) }));
	const formatOptions = $derived(
		(info?.formats ?? ['csv']).map((value) => ({
			value,
			label: value === 'csv' ? t('reports.schedule_format_csv') : value.toUpperCase()
		}))
	);
	const accountOptions = $derived(
		accounts.map((a) => ({
			value: a.username,
			// an account without an address gets no mail: its name says so
			label: a.has_email ? a.username : a.username + ' (' + t('reports.schedule_no_address') + ')'
		}))
	);
	const takesFields = $derived(!!fieldInfo?.types.includes(type) && !!fieldInfo.fields.length);
	const stopped = $derived(info ? scheduleStoppedText(info.status.stopped, stored?.owner ?? '', t) : '');
	/**
	 * A time of the schedule on the server's clock, with the zone's name: the
	 * time of day is set in that zone, so "08:00" there reads 08:00 here too.
	 * A zone the browser doesn't know gives the viewer's time.
	 */
	function when(at: string): string {
		return formatDateTime(at, { timeZone: zone || undefined });
	}
	const nextLine = $derived.by(() => {
		if (!stored) return '';
		if (!stored.enabled || !info?.next.at) return t('reports.schedule_off');
		return t('reports.schedule_next', { when: when(info.next.at) });
	});
	const lastLine = $derived.by(() => {
		if (!stored || !info) return '';
		return info.status.last_success_at
			? t('reports.schedule_last_ok', { when: when(info.status.last_success_at) })
			: t('reports.schedule_last_none');
	});
	const ownerLine = $derived(
		stored?.owner && stored.owner !== session.user?.username
			? t('reports.schedule_owner', { user: stored.owner })
			: t('reports.schedule_owner_new')
	);

	async function save() {
		tried = true;
		if (Object.keys(scheduleErrors(v, t)).length || busy) return;
		const id = reportId;
		busy = 'save';
		status = { message: '', tone: 'neutral' };
		try {
			const next = await saveReportSchedule(id, scheduleBody(v));
			onchange?.();
			if (id !== reportId) return;
			apply(next);
			status = { message: t('reports.schedule_saved'), tone: 'ok' };
		} catch (err) {
			if (id !== reportId) return;
			status = { message: t('reports.schedule_save_failed', { error: words(err) }), tone: 'error' };
		} finally {
			if (id === reportId) busy = null;
		}
	}

	async function sendNow() {
		if (busy) return;
		busy = 'send';
		status = { message: '', tone: 'neutral' };
		const id = reportId;
		try {
			const out = await sendReportNow(id);
			if (id !== reportId) return;
			status = { message: t('reports.schedule_sent_now', { count: formatNumber(out.sent) }), tone: 'ok' };
		} catch (err) {
			if (id !== reportId) return;
			status = { message: t('reports.schedule_send_failed', { error: words(err) }), tone: 'error' };
		} finally {
			if (id === reportId) busy = null;
		}
		// the last run and its reason, as the server keeps them
		try {
			const next = await getReportSchedule(id);
			if (id === reportId) info = next;
		} catch {
			// the line above already says how the send went
		}
	}

	async function remove() {
		if (busy) return;
		const id = reportId;
		const ok = await confirm({
			title: t('reports.schedule_remove_title'),
			message: t('reports.schedule_remove_confirm', { name }),
			confirmLabel: t('reports.schedule_remove'),
			confirmIcon: ICONS.delete,
			danger: true
		});
		if (!ok || id !== reportId) return;
		busy = 'remove';
		try {
			await deleteReportSchedule(id);
			onchange?.();
			if (id !== reportId) return;
			const next = await getReportSchedule(id);
			if (id !== reportId) return;
			apply(next);
			status = { message: t('reports.schedule_removed'), tone: 'ok' };
		} catch (err) {
			if (id !== reportId) return;
			status = { message: t('reports.schedule_remove_failed', { error: words(err) }), tone: 'error' };
		} finally {
			if (id === reportId) busy = null;
		}
	}
</script>

<section class="section schedule" aria-labelledby="{uid}-title">
	<div class="section-head"><h2 id="{uid}-title">{t('reports.schedule_title')}</h2></div>
	{#if loadError}
		<States
			kind="error"
			message={loadError}
			retryLabel={t('reports.try_again')}
			onretry={() => void load(reportId)}
		/>
	{:else if !info}
		<States kind="loading" message={t('reports.loading')} />
	{:else if !info.mail_ready}
		<p class="section-note needs-mail">
			{t('reports.schedule_needs_mail')}
			{#if can('server.config')}<a href={link('/settings?tab=email')}>{t('account.email_settings_link')}</a
				>{/if}
		</p>
	{:else}
		<p class="section-note">{t('reports.schedule_note')}</p>
		{#if stopped}
			<Notice tone="warning" message={stopped} />
		{:else if info.status.last_error}
			<Notice tone="danger" message={t('reports.schedule_last_failed', { error: info.status.last_error })} />
		{/if}
		{#if stored}
			<p class="runs"><span>{nextLine}</span><span>{lastLine}</span></p>
		{/if}

		<form
			class="schedule-form"
			novalidate
			onsubmit={(e) => {
				e.preventDefault();
				void save();
			}}
		>
			<Switch label={t('reports.schedule_enabled')} bind:checked={v.enabled} />
			<div class="timing">
				<Field label={t('reports.schedule_frequency')} hint={schedulePeriodText(v.frequency, t)}>
					{#snippet children(f)}
						<Select
							id={f.id}
							describedby={f.describedby}
							options={frequencyOptions}
							bind:value={v.frequency}
						/>
					{/snippet}
				</Field>
				{#if v.frequency === 'weekly'}
					<Field label={t('reports.schedule_weekday')}>
						{#snippet children(f)}
							<Select id={f.id} describedby={f.describedby} options={weekdays} bind:value={v.weekday} />
						{/snippet}
					</Field>
				{:else if v.frequency === 'monthly'}
					<Field label={t('reports.schedule_day')} hint={t('reports.schedule_day_help')}>
						{#snippet children(f)}
							<Select id={f.id} describedby={f.describedby} options={days} bind:value={v.day} />
						{/snippet}
					</Field>
				{/if}
				<Field
					label={t('reports.schedule_time')}
					hint={t('reports.schedule_time_help', { zone })}
					error={errors.time}
				>
					{#snippet children(f)}
						<Input {...f} type="time" bind:value={v.time} />
					{/snippet}
				</Field>
			</div>

			<div class="recipients">
				<div>
					<p class="group-label" aria-hidden="true">{t('reports.schedule_accounts')}</p>
					<p class="section-note" id="{uid}-accounts-help">{t('reports.schedule_accounts_help')}</p>
				</div>
				<RecordPicker
					id="{uid}-accounts"
					legend={t('reports.schedule_accounts')}
					options={accountOptions}
					value={v.users}
					describedby="{uid}-accounts-help"
					compact
					onchange={(list) => (v.users = list)}
				/>
				<div class="emails" role="group" aria-labelledby="{uid}-emails-label">
					<p class="group-label" id="{uid}-emails-label">{t('reports.schedule_emails')}</p>
					<ListEditor
						id="{uid}-emails"
						items={v.emails}
						inputmode="email"
						itemLabel={(n) => t('reports.schedule_email_n', { n: formatNumber(n) })}
						check={(entry) => scheduleAddressProblem(entry, t)}
						addLabel={t('reports.schedule_email_add')}
						onchange={(list) => (v.emails = list)}
					/>
				</div>
				{#if errors.recipients}<p class="recipients-error" role="alert">{errors.recipients}</p>{/if}
			</div>

			{#if takesFields && fieldInfo}
				<ReportFieldPicker
					fields={fieldInfo.fields}
					max={fieldInfo.max_columns}
					bind:columns={v.fields}
					bind:groupBy={v.groupBy}
					note={t('customfields.report_schedule_fields_note')}
				/>
			{/if}

			<Field label={t('reports.format')} hint={t('reports.schedule_format_help')} width="medium">
				{#snippet children(f)}
					<Select
						id={f.id}
						describedby={f.describedby}
						width={f.width}
						options={formatOptions}
						bind:value={v.format}
					/>
				{/snippet}
			</Field>

			<p class="section-note owner">{ownerLine}</p>
			<div class="actions">
				<Button type="submit" variant="primary" busy={busy === 'save'} disabled={!!busy && busy !== 'save'}
					>{t('reports.schedule_save')}</Button
				>
				{#if stored}
					<Button busy={busy === 'send'} disabled={!!busy && busy !== 'send'} onclick={() => void sendNow()}
						>{t('reports.schedule_send_now')}</Button
					>
					<Button
						variant="ghost"
						icon={ICONS.delete}
						busy={busy === 'remove'}
						disabled={!!busy && busy !== 'remove'}
						onclick={() => void remove()}>{t('reports.schedule_remove')}</Button
					>
				{/if}
			</div>
			<FormStatus message={status.message} tone={status.tone} />
		</form>
	{/if}
</section>

<style>
	.schedule-form {
		display: flex;
		flex-direction: column;
		gap: var(--space-4);
		margin-top: var(--space-4);
	}
	.timing {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(13rem, 1fr));
		gap: var(--space-4);
		align-items: start;
	}
	.recipients {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
	}
	.group-label {
		margin: 0 0 var(--space-1);
		font-weight: var(--strong);
	}
	.recipients .section-note {
		margin: 0;
	}
	.runs {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-1) var(--space-5);
		margin: var(--space-2) 0 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.recipients-error {
		margin: 0;
		color: var(--danger);
		font-size: var(--text-sm);
	}
	.owner {
		margin: 0;
	}
	.actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
</style>
