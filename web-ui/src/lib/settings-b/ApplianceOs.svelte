<!--
  VM appliance OS security updates section on Server > Updates.
  Shows pending Debian security updates, last run, reboot status, nightly
  window settings (start hour, duration 1-8h, auto-restart toggle), and a
  Restart now button when an update requires a reboot.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import {
		getApplianceState,
		restartApplianceOS,
		saveApplianceOS,
		type ApplianceView,
		type StepUpProof
	} from '#lib/api/settings-system.ts';
	import { errorText } from '#lib/util/error-text.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import Facts from '#lib/ui/Facts.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import Time from '#lib/ui/Time.svelte';
	import { toast } from '#lib/ui/toasts.svelte.ts';

	interface Props {
		appliance: ApplianceView;
		onupdated: (next: ApplianceView) => void;
	}

	let { appliance, onupdated }: Props = $props();

	const os = $derived(appliance.os);
	const needsPassword = $derived(appliance.step_up?.password !== false);
	const needsCode = $derived(!!appliance.step_up?.code);

	let windowStart = $state(untrack(() => appliance.os?.settings.window_start_hours ?? 3));
	let windowHours = $state(untrack(() => appliance.os?.settings.window_hours ?? 3));
	let restart = $state(untrack(() => appliance.os?.settings.restart ?? true));
	let saving = $state(false);
	let saveError = $state('');

	let askRestart = $state(false);
	let restarting = $state(false);
	let confirmPassword = $state('');
	let confirmCode = $state('');
	let restartError = $state('');

	const dirty = $derived(
		!!os &&
			(windowStart !== os.settings.window_start_hours ||
				windowHours !== os.settings.window_hours ||
				restart !== os.settings.restart)
	);

	const hourOptions = Array.from({ length: 24 }, (_, h) => ({
		value: h,
		label: `${String(h).padStart(2, '0')}:00`
	}));

	const durationOptions = $derived(
		Array.from({ length: 8 }, (_, i) => ({
			value: i + 1,
			label: t('updates.appliance.os_window_hours_value', { hours: formatNumber(i + 1) })
		}))
	);

	$effect(() => {
		if (!os?.waiting && !os?.restart_waiting) return;
		const timer = setInterval(() => {
			getApplianceState()
				.then(onupdated)
				.catch(() => {});
		}, 3000);
		return () => clearInterval(timer);
	});

	async function saveWindow(ev: SubmitEvent) {
		ev.preventDefault();
		saving = true;
		saveError = '';
		try {
			const next = await saveApplianceOS({
				window_start_hours: windowStart,
				window_hours: windowHours,
				restart
			});
			onupdated(next);
			toast.success(t('updates.appliance.os_waiting_note'));
		} catch (err) {
			saveError = errorText(err, t('updates.appliance.os_save_failed'));
		} finally {
			saving = false;
		}
	}

	async function submitRestart(ev: SubmitEvent) {
		ev.preventDefault();
		const proof: StepUpProof = {};
		if (needsPassword) proof.password = confirmPassword;
		if (needsCode) proof.code = confirmCode.trim();
		restarting = true;
		restartError = '';
		try {
			const next = await restartApplianceOS(proof);
			askRestart = false;
			onupdated(next);
		} catch (err) {
			restartError = errorText(err, t('errors.server_error'));
		} finally {
			restarting = false;
		}
	}
</script>

{#snippet lastRun()}
	<Time value={os?.status?.last_run} />
{/snippet}
{#snippet checkedAt()}
	<Time value={os?.status?.at} />
{/snippet}
{#snippet securitySince()}
	<Time value={os?.status?.security_since} />
{/snippet}

{#if os?.available}
	<section class="section" id="appliance-os-section" aria-labelledby="appliance-os-title">
		<h2 id="appliance-os-title">{t('updates.appliance.os_title')}</h2>

		{#if os.status}
			{@const st = os.status}
			<Facts
				items={[
					{
						label: t('updates.appliance.os_waiting'),
						value: st.updates
							? t('updates.appliance.os_waiting_value', {
									all: formatNumber(st.updates),
									security: formatNumber(st.security_updates)
								})
							: null
					},
					...(st.security_since ? [{ label: t('updates.appliance.os_since'), value: securitySince }] : []),
					...(st.last_run ? [{ label: t('updates.appliance.os_last_run'), value: lastRun }] : []),
					{
						label: t('updates.appliance.os_restart'),
						value: st.restart_needed
							? t('updates.appliance.os_restart_needed', {
									packages: (st.restart_packages ?? []).join(', ') || 'kernel'
								})
							: t('updates.appliance.os_restart_none')
					},
					{
						label: t('updates.appliance.os_clock'),
						value: st.clock_synced
							? t('updates.appliance.os_clock_synced')
							: t('updates.appliance.os_clock_not_synced')
					},
					...(st.at ? [{ label: t('updates.appliance.os_checked'), value: checkedAt }] : [])
				]}
			/>
			{#if st.read_error}
				<Notice tone="warning" message={t('updates.appliance.os_read_error', { error: st.read_error })} />
			{/if}
		{:else}
			<p class="section-note">{t('updates.appliance.os_not_yet')}</p>
		{/if}

		{#if os.waiting}
			<Notice tone="info" message={t('updates.appliance.os_waiting_note')} />
		{/if}
		{#if os.restart_waiting}
			<Notice tone="warning" message={t('updates.appliance.os_restart_waiting')} />
		{/if}
		{#if saveError}
			<Notice tone="danger" role="alert" message={saveError} />
		{/if}

		<form class="form-column stack" onsubmit={saveWindow}>
			<div class="window-row">
				<Field
					label={t('updates.appliance.os_window')}
					hint={t('updates.appliance.os_window_hint')}
					id="appliance-os-start"
				>
					{#snippet children(f)}
						<Select {...f} options={hourOptions} bind:value={windowStart} />
					{/snippet}
				</Field>

				<Field
					label={t('updates.appliance.os_window_hours')}
					hint={t('updates.appliance.os_window_hours_hint')}
					id="appliance-os-hours"
				>
					{#snippet children(f)}
						<Select {...f} options={durationOptions} bind:value={windowHours} />
					{/snippet}
				</Field>
			</div>

			<Switch
				id="appliance-os-restart"
				label={t('updates.appliance.os_restart_switch')}
				hint={t('updates.appliance.os_restart_switch_hint')}
				bind:checked={restart}
			/>

			<div class="settings-inline-controls">
				<Button
					id="appliance-os-save-btn"
					type="submit"
					variant="primary"
					busy={saving}
					disabled={!dirty || saving}
				>
					{t('updates.appliance.os_save')}
				</Button>
				{#if os.status?.restart_needed}
					<Button
						id="appliance-os-restart-btn"
						disabled={os.restart_waiting}
						onclick={() => {
							confirmPassword = '';
							confirmCode = '';
							restartError = '';
							askRestart = true;
						}}
					>
						{t('updates.appliance.os_restart_now')}
					</Button>
				{/if}
			</div>
		</form>
	</section>
{/if}

{#if askRestart}
	<Dialog
		title={t('updates.appliance.os_restart_now_title')}
		onclose={() => !restarting && (askRestart = false)}
	>
		<form id="appliance-os-restart-form" class="dialog-form" onsubmit={submitRestart}>
			<p>{t('updates.appliance.os_restart_now_message')}</p>
			{#if restartError}
				<Notice tone="danger" role="alert" message={restartError} />
			{/if}
			{#if needsPassword}
				<Field label={t('updates.appliance.confirm_password')} id="appliance-os-restart-password">
					{#snippet children(f)}
						<Input
							{...f}
							type="password"
							autocomplete="current-password"
							required
							bind:value={confirmPassword}
						/>
					{/snippet}
				</Field>
			{/if}
			{#if needsCode}
				<Field label={t('updates.appliance.confirm_code')} id="appliance-os-restart-code">
					{#snippet children(f)}
						<Input
							{...f}
							inputmode="numeric"
							autocomplete="one-time-code"
							required
							bind:value={confirmCode}
						/>
					{/snippet}
				</Field>
			{/if}
		</form>
		{#snippet footer()}
			<Button disabled={restarting} onclick={() => (askRestart = false)}>{t('actions.cancel')}</Button>
			<Button type="submit" form="appliance-os-restart-form" variant="primary" busy={restarting}>
				{t('updates.appliance.os_restart_now')}
			</Button>
		{/snippet}
	</Dialog>
{/if}

<style>
	.stack {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
	}
	.window-row {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
		gap: var(--space-3);
	}
	.dialog-form {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
	}
</style>
