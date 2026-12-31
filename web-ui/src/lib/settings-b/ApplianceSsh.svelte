<!--
  VM appliance SSH management section on Server > Updates.
  SSH is off by default; enabling it accepts public keys for the admin account
  (which has passwordless sudo) after confirming the signed-in admin's password.
-->
<script lang="ts">
	import {
		getApplianceState,
		saveApplianceSSH,
		type ApplianceView,
		type StepUpProof
	} from '#lib/api/settings-system.ts';
	import { errorText } from '#lib/util/error-text.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import Facts from '#lib/ui/Facts.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Textarea from '#lib/ui/Textarea.svelte';
	import Time from '#lib/ui/Time.svelte';

	interface Props {
		appliance: ApplianceView;
		onupdated: (next: ApplianceView) => void;
	}

	let { appliance, onupdated }: Props = $props();

	const ssh = $derived(appliance.ssh);
	const needsPassword = $derived(appliance.step_up?.password !== false);
	const needsCode = $derived(!!appliance.step_up?.code);

	const SSH_KEY_EXAMPLE = 'ssh-ed25519 AAAAC3Nza… you@laptop';

	let keys = $state('');
	let busy = $state(false);
	let pendingEnable = $state<boolean | null>(null);
	let confirmPassword = $state('');
	let confirmCode = $state('');
	let dialogError = $state('');

	$effect(() => {
		if (!ssh?.waiting && !ssh?.confirm.length) return;
		const timer = setInterval(() => {
			getApplianceState()
				.then(onupdated)
				.catch(() => {});
		}, 3000);
		return () => clearInterval(timer);
	});

	function ask(enable: boolean) {
		confirmPassword = '';
		confirmCode = '';
		dialogError = '';
		pendingEnable = enable;
	}

	async function submit(ev: SubmitEvent) {
		ev.preventDefault();
		if (pendingEnable === null) return;
		const proof: StepUpProof = {};
		if (needsPassword) proof.password = confirmPassword;
		if (needsCode) proof.code = confirmCode.trim();
		busy = true;
		dialogError = '';
		try {
			const next = await saveApplianceSSH(pendingEnable, pendingEnable ? keys : '', proof);
			if (pendingEnable) keys = '';
			pendingEnable = null;
			onupdated(next);
		} catch (err) {
			dialogError = errorText(err, t('updates.appliance.ssh_save_failed'));
		} finally {
			busy = false;
		}
	}
</script>

{#snippet stateText()}
	{ssh?.enabled
		? t('updates.appliance.ssh_on_for', { user: ssh.user || 'admin' })
		: t('updates.appliance.ssh_off')}
{/snippet}
{#snippet keyList()}
	<span class="key-list">
		{#each ssh?.keys ?? [] as k (k.fingerprint)}
			<span class="mono">{k.fingerprint}{k.comment ? ` ${k.comment}` : ''}</span>
		{/each}
	</span>
{/snippet}
{#snippet changedAt()}
	<Time value={ssh?.changed_at} />
{/snippet}

{#if ssh?.available}
	<section class="section" id="appliance-ssh-section" aria-labelledby="appliance-ssh-title">
		<h2 id="appliance-ssh-title">{t('updates.appliance.ssh_title')}</h2>
		<p class="section-note">{t('updates.appliance.ssh_intro')}</p>

		<Facts
			items={[
				{ label: t('updates.appliance.ssh_state'), value: stateText },
				{ label: t('updates.appliance.ssh_keys'), value: ssh.keys.length ? keyList : null },
				...(ssh.changed_at ? [{ label: t('updates.appliance.ssh_changed'), value: changedAt }] : []),
				...(ssh.changed_by ? [{ label: t('updates.appliance.ssh_changed_by'), value: ssh.changed_by }] : [])
			]}
		/>

		{#if ssh.waiting}
			<Notice tone="info" message={t('updates.appliance.ssh_waiting')} />
		{:else if ssh.confirm.length}
			<Notice tone="info" message={t('updates.appliance.ssh_confirm')} />
		{:else if ssh.error}
			<Notice tone="danger" message={t('updates.appliance.ssh_failed', { error: ssh.error })} />
		{/if}

		<div class="form-column stack">
			<Field
				label={t('updates.appliance.ssh_keys_label')}
				hint={t('updates.appliance.ssh_keys_hint')}
				id="appliance-ssh-keys"
			>
				{#snippet children(f)}
					<Textarea
						{...f}
						rows={3}
						spellcheck={false}
						autocomplete="off"
						placeholder={SSH_KEY_EXAMPLE}
						bind:value={keys}
					/>
				{/snippet}
			</Field>

			<div class="settings-inline-controls">
				<Button
					id="appliance-ssh-on-btn"
					variant="primary"
					disabled={busy || !keys.trim()}
					onclick={() => ask(true)}
				>
					{ssh.enabled ? t('updates.appliance.ssh_save_keys') : t('updates.appliance.ssh_switch_on')}
				</Button>
				{#if ssh.enabled}
					<Button id="appliance-ssh-off-btn" disabled={busy} onclick={() => ask(false)}>
						{t('updates.appliance.ssh_switch_off')}
					</Button>
				{/if}
			</div>
			{#if ssh.enabled}
				<p class="hint">{t('updates.appliance.ssh_off_note')}</p>
			{/if}
		</div>
	</section>
{/if}

{#if pendingEnable !== null}
	<Dialog
		title={pendingEnable ? t('updates.appliance.ssh_on_title') : t('updates.appliance.ssh_off_title')}
		onclose={() => !busy && (pendingEnable = null)}
	>
		<form id="appliance-ssh-confirm-form" class="dialog-form" onsubmit={submit}>
			<p>{pendingEnable ? t('updates.appliance.ssh_on_message') : t('updates.appliance.ssh_off_message')}</p>
			{#if dialogError}
				<Notice tone="danger" role="alert" message={dialogError} />
			{/if}
			{#if needsPassword}
				<Field label={t('updates.appliance.confirm_password')} id="appliance-ssh-password">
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
				<Field label={t('updates.appliance.confirm_code')} id="appliance-ssh-code">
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
			<Button disabled={busy} onclick={() => (pendingEnable = null)}>{t('actions.cancel')}</Button>
			<Button type="submit" form="appliance-ssh-confirm-form" variant="primary" {busy}>
				{pendingEnable ? t('updates.appliance.ssh_on_confirm') : t('updates.appliance.ssh_off_confirm')}
			</Button>
		{/snippet}
	</Dialog>
{/if}

<style>
	.stack {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
	}
	.key-list {
		display: flex;
		flex-direction: column;
		gap: var(--space-1);
	}
	.mono {
		font-family: var(--mono);
		font-size: var(--text-sm);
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
