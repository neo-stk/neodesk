<!--
  VM appliance and Docker Compose host-updater controls on Server > Updates.
  Shows live update progress surviving restarts, disk space (on VM appliance),
  last update outcome, Go back to previous version (for super admins), and offline .tar bundle
  upload (on VM appliance). Sensitive actions confirm the signed-in admin's
  password (and second factor if enabled) in a Dialog before submitting.
-->
<script lang="ts">
	import {
		errorText,
		getApplianceState,
		goBackAppliance,
		installApplianceUpdate,
		uploadApplianceBundle,
		type ApplianceView,
		type StepUpProof
	} from '#lib/api/settings-system.ts';
	import { formatBytes } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import Facts, { type Fact } from '#lib/ui/Facts.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import Time from '#lib/ui/Time.svelte';
	import { session } from '#lib/state/session.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';

	interface Props {
		appliance: ApplianceView;
		availableVersion?: string | null;
		onupdated: (next: ApplianceView) => void;
	}

	let { appliance, availableVersion = null, onupdated }: Props = $props();

	let busy = $state(false);
	let uploadInput = $state<HTMLInputElement | null>(null);
	let pendingAction = $state<
		| { kind: 'install'; version: string }
		| { kind: 'go_back'; version: string }
		| { kind: 'upload'; file: File }
		| null
	>(null);
	let confirmPassword = $state('');
	let confirmCode = $state('');
	let dialogError = $state('');

	/** What the last update's backup could not read: it stopped for that */
	const missing = $derived(
		appliance.appliance && appliance.last_result?.outcome === 'failed'
			? (appliance.last_result.missing ?? [])
			: []
	);
	const missingNames = $derived(missing.map((m) => (m.label ? `${m.label} (${m.name})` : m.name)).join(', '));
	/** For one update only: off again once it is asked for */
	let withoutBackup = $state(false);
	const accept = $derived(withoutBackup ? missing.map((m) => m.name) : []);

	const needsPassword = $derived(appliance.step_up?.password !== false);
	const needsCode = $derived(!!appliance.step_up?.code);
	const inProgress = $derived(appliance.request_waiting || !!appliance.progress);

	// Poll every 3 s while an update or rollback is running or waiting, surviving server restarts.
	$effect(() => {
		if (!inProgress) return;
		const startVersion = appliance.version;
		const timer = setInterval(() => {
			getApplianceState()
				.then((next) => {
					onupdated(next);
					if (
						next.version &&
						startVersion &&
						next.version !== startVersion &&
						!next.progress &&
						!next.request_waiting
					) {
						location.reload();
					}
				})
				.catch(() => {
					/* Server or container is restarting; keep polling until it answers again */
				});
		}, 3000);
		return () => clearInterval(timer);
	});

	const stepMessage = $derived.by(() => {
		const p = appliance.progress;
		if (!p) {
			if (appliance.request_waiting) {
				return t('updates.appliance.requested_note', { version: availableVersion || '' });
			}
			return '';
		}
		const v = p.version || availableVersion || '';
		switch (p.step) {
			case 'download':
				return t('updates.appliance.step_download', { version: v });
			case 'check':
				return t('updates.appliance.step_check', { version: v });
			case 'backup':
				return t('updates.appliance.step_backup', { version: v });
			case 'install':
				return t('updates.appliance.step_install', { version: v });
			case 'go_back':
				return t('updates.appliance.step_go_back');
			default:
				return t('updates.appliance.step_install', { version: v });
		}
	});

	const outcomeInfo = $derived.by(() => {
		const r = appliance.last_result;
		if (!r || !r.outcome) return null;
		const params = { from: r.from || '?', to: r.to || '?' };
		switch (r.outcome) {
			case 'installed':
			case 'updated':
				return { tone: 'good' as const, text: t('updates.appliance.outcome_installed', params) };
			case 'rolled_back':
				return { tone: 'danger' as const, text: t('updates.appliance.outcome_rolled_back', params) };
			case 'went_back':
				return { tone: 'info' as const, text: t('updates.appliance.outcome_went_back', params) };
			case 'failed':
				return { tone: 'danger' as const, text: t('updates.appliance.outcome_failed', params) };
			default:
				return null;
		}
	});

	const diskFacts = $derived<Fact[]>(
		appliance.disk
			? [
					{
						label: t('updates.appliance.disk_space'),
						value: diskValue
					}
				]
			: []
	);

	function openDialog(
		action:
			| { kind: 'install'; version: string }
			| { kind: 'go_back'; version: string }
			| { kind: 'upload'; file: File }
	) {
		confirmPassword = '';
		confirmCode = '';
		dialogError = '';
		pendingAction = action;
	}

	function onPickFile(ev: Event) {
		const input = ev.currentTarget as HTMLInputElement;
		const file = input.files?.[0];
		input.value = '';
		if (!file) return;
		openDialog({ kind: 'upload', file });
	}

	async function submitDialog(ev: SubmitEvent) {
		ev.preventDefault();
		const action = pendingAction;
		if (!action) return;
		const proof: StepUpProof = {};
		if (needsPassword) proof.password = confirmPassword;
		if (needsCode) proof.code = confirmCode.trim();
		busy = true;
		dialogError = '';
		try {
			let next: ApplianceView;
			if (action.kind === 'install') {
				next = await installApplianceUpdate(action.version, proof, accept);
			} else if (action.kind === 'go_back') {
				next = await goBackAppliance(proof);
			} else {
				next = await uploadApplianceBundle(action.file, proof, accept);
				toast.success(t('updates.appliance.uploaded', { version: next.progress?.version || '' }));
			}
			pendingAction = null;
			withoutBackup = false;
			onupdated(next);
		} catch (err) {
			const fallback =
				action.kind === 'go_back'
					? t('updates.appliance.go_back_failed')
					: action.kind === 'upload'
						? t('updates.appliance.upload_failed')
						: t('updates.install_failed');
			dialogError = errorText(err, fallback);
		} finally {
			busy = false;
		}
	}
</script>

{#snippet diskValue()}
	{#if appliance.disk}
		{@const tone =
			appliance.disk.status === 'critical' ? 'danger' : appliance.disk.status === 'low' ? 'warning' : 'good'}
		<Status
			{tone}
			label={t('updates.appliance.disk_free', {
				free: formatBytes(appliance.disk.free_bytes),
				total: formatBytes(appliance.disk.total_bytes)
			})}
		/>
	{/if}
{/snippet}

{#if appliance.appliance || appliance.docker_helper}
	<div class="appliance-updates" data-mode={appliance.appliance ? 'appliance' : 'docker-helper'}>
		{#if appliance.docker_helper && !appliance.appliance}
			<p class="hint">{t('updates.appliance.docker_helper_hint')}</p>
		{/if}

		{#if diskFacts.length}
			<Facts items={diskFacts} />
		{/if}

		{#if inProgress && stepMessage}
			<Notice tone="info" role="status" message={stepMessage} />
		{/if}

		{#if outcomeInfo && appliance.last_result}
			<Notice tone={outcomeInfo.tone === 'good' ? 'info' : outcomeInfo.tone}>
				<p>
					{outcomeInfo.text}{#if appliance.last_result.at}, <Time value={appliance.last_result.at} />{/if}
				</p>
				{#if missing.length}
					<p>{t('updates.appliance.lacks_note')}</p>
					<ul class="missing">
						{#each missing as m (m.name)}
							<li><strong>{m.label ? `${m.label} (${m.name})` : m.name}</strong>: {m.reason}</li>
						{/each}
					</ul>
				{:else if appliance.last_result.error}
					<p class="hint">{appliance.last_result.error}</p>
				{/if}
			</Notice>
		{/if}

		{#if missing.length && !inProgress}
			<Switch
				label={t('updates.appliance.lacks_switch')}
				hint={t('updates.appliance.lacks_hint', { missing: missingNames })}
				disabled={busy}
				bind:checked={withoutBackup}
			/>
		{/if}

		<div class="appliance-actions">
			{#if appliance.appliance && availableVersion}
				<Button
					id="appliance-install-btn"
					variant="primary"
					icon="system_update"
					disabled={inProgress || busy}
					onclick={() => openDialog({ kind: 'install', version: availableVersion })}
				>
					{t('updates.install')} ({availableVersion})
				</Button>
			{/if}

			{#if appliance.previous_version && session.isSuperAdmin}
				{@const prev = appliance.previous_version}
				<Button
					id="appliance-go-back-btn"
					disabled={inProgress || busy}
					onclick={() => openDialog({ kind: 'go_back', version: prev })}
				>
					{t('updates.appliance.go_back', { version: prev })}
				</Button>
			{/if}

			{#if appliance.can_upload}
				<input
					bind:this={uploadInput}
					type="file"
					accept=".tar,application/x-tar"
					class="sr-only"
					onchange={onPickFile}
				/>
				<Button id="appliance-upload-btn" disabled={inProgress || busy} onclick={() => uploadInput?.click()}>
					{t('updates.appliance.upload')}
				</Button>
			{/if}
		</div>

		{#if appliance.can_upload}
			<p class="hint">{t('updates.appliance.upload_hint')}</p>
		{/if}
	</div>
{/if}

{#if pendingAction}
	{@const title =
		pendingAction.kind === 'go_back'
			? t('updates.appliance.go_back_title', { version: pendingAction.version })
			: pendingAction.kind === 'upload'
				? t('updates.appliance.upload')
				: t('updates.confirm_title')}
	{@const message =
		pendingAction.kind === 'go_back'
			? t('updates.appliance.go_back_message', { version: pendingAction.version })
			: t('updates.appliance.install_message')}
	{@const submitLabel =
		pendingAction.kind === 'go_back' ? t('updates.appliance.go_back_confirm') : t('updates.install')}
	<Dialog {title} onclose={() => !busy && (pendingAction = null)}>
		<form id="appliance-confirm-form" class="dialog-form" onsubmit={submitDialog}>
			<p>{message}</p>
			{#if accept.length && pendingAction.kind !== 'go_back'}
				<Notice tone="warning" message={t('updates.appliance.lacks_confirm', { missing: missingNames })} />
			{/if}
			{#if dialogError}
				<Notice tone="danger" role="alert" message={dialogError} />
			{/if}
			{#if needsPassword}
				<Field label={t('updates.appliance.confirm_password')} id="appliance-confirm-password">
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
				<Field label={t('updates.appliance.confirm_code')} id="appliance-confirm-code">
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
			<Button disabled={busy} onclick={() => (pendingAction = null)}>{t('actions.cancel')}</Button>
			<Button type="submit" form="appliance-confirm-form" variant="primary" {busy}>{submitLabel}</Button>
		{/snippet}
	</Dialog>
{/if}

<style>
	.appliance-updates {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
		margin-top: var(--space-2);
	}
	.appliance-actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
		align-items: center;
	}
	.missing {
		margin: 0;
		padding-inline-start: var(--space-5);
		overflow-wrap: anywhere;
	}
	.dialog-form {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
	}
	.hint {
		color: var(--text-muted);
		font-size: var(--text-sm);
		margin: 0;
	}
</style>
