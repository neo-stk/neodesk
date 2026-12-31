<!--
  Device password of one computer, set from the console: its state (set,
  waiting for the computer, changed at the computer, refused), who set it
  and when, and what the computer's client can take. Set a typed password,
  let the server generate one, remove it, and keep it with a policy. A
  stock RustDesk client can't take one, so Set and Generate stay away and
  the server refuses them (stock_client). Show
  reveals it for a short time to an account with Show device passwords,
  after its password and the code of its second factor, or its passkey
  (the passkey's proof goes where the code would go, as in Sign in as);
  nothing else ever shows it.
-->
<script lang="ts">
	import { onDestroy } from 'svelte';
	import { ApiError } from '#lib/api/client.ts';
	import {
		getDevicePassword,
		removeDevicePassword,
		revealPassword,
		setDevicePassword,
		type DevicePasswordStatus
	} from '#lib/api/devicePassword.ts';
	import { confirmWithPasskey, PasskeyCancelled, passkeysSupported } from '#lib/api/passkeys.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import States from '#lib/ui/States.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Time from '#lib/ui/Time.svelte';
	import User from '#lib/ui/User.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import DevicePasswordPolicy from '../DevicePasswordPolicy.svelte';
	import { deviceName, type DeviceLike } from '../model.ts';

	let { device, settle }: { device: DeviceLike; settle: (done: true | null) => void } = $props();

	let status = $state.raw<DevicePasswordStatus | null>(null);
	let loadError = $state('');
	let newPassword = $state('');
	let busy = $state<'' | 'set' | 'generate' | 'remove' | 'show'>('');
	let error = $state('');
	let proofPassword = $state('');
	let proofCode = $state('');
	let shown = $state('');
	const canPasskey = passkeysSupported();
	/** Confirm with a passkey instead of typing the app's code */
	let withPasskey = $state(false);
	let hideTimer: ReturnType<typeof setTimeout> | null = null;

	function code(err: unknown): string {
		if (err instanceof ApiError) return err.code || err.message;
		return err instanceof Error ? err.message : String(err);
	}

	/** A refused save or show in the sheet's words */
	function refusal(err: unknown): string {
		const c = code(err);
		const known: Record<string, string> = {
			password_too_short: t('devices.device_password_error_short'),
			password_too_long: t('devices.device_password_error_long'),
			password_spaces_around: t('devices.device_password_error_spaces'),
			control_character: t('devices.device_password_error_control'),
			invalid_text: t('devices.device_password_error_control'),
			vault_unavailable: t('devices.device_password_unavailable'),
			stock_client: t('devices.device_password_client_stock'),
			second_factor_required: t('devices.device_password_show_needs_2fa'),
			password_required: t('devices.device_password_error_proof'),
			code_required: t('devices.device_password_error_proof'),
			wrong_password: t('devices.device_password_error_proof'),
			wrong_code: t('devices.device_password_error_proof'),
			account_locked: t('auth.too_many_attempts'),
			too_many_codes: err instanceof Error ? err.message : ''
		};
		return known[c] ?? (c || t('devices.device_password_save_failed'));
	}

	async function load() {
		try {
			status = await getDevicePassword(device.id);
			const needs = status.show_needs;
			withPasskey = needs.code && needs.passkey && canPasskey && !needs.app;
		} catch (err) {
			loadError = code(err);
		}
	}

	$effect(() => {
		void load();
	});

	function hide() {
		shown = '';
		if (hideTimer) clearTimeout(hideTimer);
		hideTimer = null;
	}
	onDestroy(hide);

	async function save(generate: boolean) {
		error = '';
		if (!generate && newPassword.length < 8) {
			error = t('devices.device_password_error_short');
			return;
		}
		busy = generate ? 'generate' : 'set';
		try {
			status = await setDevicePassword(device.id, generate ? { generate: true } : { password: newPassword });
			newPassword = '';
			hide();
			toast.success(t('devices.device_password_saved_toast'));
			await load();
		} catch (err) {
			error = refusal(err);
		} finally {
			busy = '';
		}
	}

	async function remove() {
		const ok = await confirm({
			title: t('devices.device_password_remove'),
			message: t('devices.device_password_remove_confirm', { id: device.id }),
			confirmLabel: t('devices.device_password_remove'),
			danger: true
		});
		if (!ok) return;
		busy = 'remove';
		error = '';
		try {
			status = await removeDevicePassword(device.id);
			hide();
			toast.success(t('devices.device_password_removed_toast'));
			await load();
		} catch (err) {
			error = refusal(err);
		} finally {
			busy = '';
		}
	}

	async function show() {
		busy = 'show';
		error = '';
		try {
			let proof = proofCode.trim();
			if (withPasskey) {
				try {
					proof = await confirmWithPasskey();
				} catch (err) {
					const message =
						err instanceof PasskeyCancelled
							? t('auth.passkey_cancelled')
							: err instanceof Error
								? err.message
								: '';
					error = message || t('auth.passkey_not_accepted');
					return;
				}
			}
			const out = await revealPassword(device.id, { password: proofPassword, code: proof });
			shown = out.password;
			proofPassword = '';
			proofCode = '';
			if (hideTimer) clearTimeout(hideTimer);
			hideTimer = setTimeout(hide, Math.max(5, out.hideAfter) * 1000);
		} catch (err) {
			error = refusal(err);
		} finally {
			busy = '';
		}
	}

	const stateLine = $derived.by((): { tone: 'good' | 'warning' | 'neutral' | 'danger'; label: string } => {
		const st = status;
		if (!st || (!st.set && st.op !== 'clear'))
			return { tone: 'neutral', label: t('devices.device_password_state_none') };
		if (st.op === 'clear') return { tone: 'neutral', label: t('devices.device_password_state_clearing') };
		switch (st.state) {
			case 'applied':
				return { tone: 'good', label: t('devices.device_password_state_applied') };
			case 'changed':
				return { tone: 'warning', label: t('devices.device_password_state_changed') };
			case 'refused':
				return {
					tone: 'danger',
					label:
						st.state_reason === 'locked'
							? t('devices.device_password_state_locked')
							: t('devices.device_password_state_refused', { reason: st.state_reason })
				};
			default:
				return { tone: 'neutral', label: t('devices.device_password_state_pending') };
		}
	});
</script>

<Sheet
	title={t('devices.device_password_title', { name: deviceName(device) || device.id })}
	subtitle={t('devices.device_password_action_desc')}
	status={loadError || error}
	statusTone={loadError || error ? 'error' : 'neutral'}
	onclose={() => settle(null)}
>
	{#if status && !status.available}
		<p class="note" role="alert">{t('devices.device_password_unavailable')}</p>
	{:else if status}
		<FormSection title={t('devices.device_password_action')}>
			<p class="note">{t('devices.device_password_intro')}</p>
			{#if status.client === 'stock'}
				<p class="note" role="alert">{t('devices.device_password_client_stock')}</p>
			{:else if status.client === 'needs_update'}
				<p class="note" role="alert">{t('devices.device_password_client_update')}</p>
			{:else if status.waits_for_administrator}
				<p class="note" role="alert">{t('devices.waits_for_administrator')}</p>
			{/if}
			<p class="state-line"><Status tone={stateLine.tone} label={stateLine.label} /></p>
			{#if status.set && status.set_at}
				<p class="updated">
					{t('devices.device_password_set_by')}:
					{#if status.set_by}<User user={status.set_by} />{:else}{t(
							'devices.device_password_set_by_server'
						)}{/if},
					<Time value={status.set_at} relative={false} />
					{#if status.state === 'changed' && status.changed_at}
						; {t('devices.device_password_changed_on')} <Time value={status.changed_at} relative={false} />
					{/if}
				</p>
			{/if}
		</FormSection>

		{#if status.may_set && status.client !== 'stock'}
			<FormSection title={t('devices.device_password_set')}>
				<Field label={t('devices.device_password_new')} hint={t('devices.device_password_new_hint')}>
					{#snippet children(f)}
						<Input
							{...f}
							type="password"
							width="medium"
							autocomplete="new-password"
							bind:value={newPassword}
						/>
					{/snippet}
				</Field>
				<div class="buttons">
					<Button variant="primary" busy={busy === 'set'} onclick={() => void save(false)}
						>{t('devices.device_password_set')}</Button
					>
					<Button busy={busy === 'generate'} onclick={() => void save(true)}
						>{t('devices.device_password_generate')}</Button
					>
				</div>
				<p class="note">{t('devices.device_password_generate_hint')}</p>
			</FormSection>
		{/if}

		{#if status.may_show && status.set}
			<FormSection title={t('devices.device_password_show')}>
				{#if shown}
					<p class="shown" aria-live="polite">
						<code>{shown}</code>
						<Button onclick={hide}>{t('devices.device_password_hide')}</Button>
					</p>
				{:else if !status.show_needs.code}
					<p class="note">{t('devices.device_password_show_needs_2fa')}</p>
				{:else}
					<p class="note">{t('devices.device_password_show_desc')}</p>
					{#if status.show_needs.password}
						<Field label={t('devices.device_password_your_password')}>
							{#snippet children(f)}
								<Input
									{...f}
									type="password"
									width="medium"
									autocomplete="current-password"
									bind:value={proofPassword}
								/>
							{/snippet}
						</Field>
					{/if}
					{#if withPasskey}
						<p class="note">{t('devices.device_password_passkey_note')}</p>
						{#if status.show_needs.app}
							<Button variant="link" onclick={() => (withPasskey = false)}
								>{t('impersonation.use_app_code')}</Button
							>
						{/if}
					{:else if status.show_needs.passkey && !status.show_needs.app}
						<Notice tone="warning" message={t('auth.passkey_unavailable')} />
					{:else}
						<Field label={t('devices.device_password_code')}>
							{#snippet children(f)}
								<Input
									{...f}
									width="short"
									inputmode="numeric"
									autocomplete="one-time-code"
									bind:value={proofCode}
								/>
							{/snippet}
						</Field>
						{#if status.show_needs.passkey && canPasskey}
							<Button variant="link" onclick={() => (withPasskey = true)}
								>{t('impersonation.use_passkey')}</Button
							>
						{/if}
					{/if}
					<div>
						<Button
							flush
							icon={ICONS.password}
							busy={busy === 'show'}
							disabled={!withPasskey && status.show_needs.passkey && !status.show_needs.app}
							onclick={() => void show()}>{t('devices.device_password_show')}</Button
						>
					</div>
				{/if}
			</FormSection>
		{/if}

		{#if status.may_set}
			<FormSection title={t('devices.device_password_policy')}>
				<DevicePasswordPolicy
					targetType="device"
					targetId={device.id}
					idPrefix="dev-password"
					offerGenerate={false}
				/>
			</FormSection>
			{#if status.set}
				<FormSection title={t('devices.device_password_remove')}>
					<p class="note">{t('devices.device_password_remove_desc')}</p>
					<div>
						<Button
							icon={ICONS.delete}
							variant="danger"
							busy={busy === 'remove'}
							onclick={() => void remove()}>{t('devices.device_password_remove')}</Button
						>
					</div>
				</FormSection>
			{/if}
		{/if}
	{:else if !loadError}
		<States kind="loading" lines={4} />
	{/if}
	{#snippet footer()}
		<Button class="sheet-footer-start" onclick={() => settle(true)}>{t('actions.close')}</Button>
	{/snippet}
</Sheet>

<style>
	.state-line,
	.updated,
	.note,
	.shown {
		margin: 0;
	}
	.updated,
	.note {
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.buttons {
		display: flex;
		gap: var(--space-2, 0.5rem);
		flex-wrap: wrap;
	}
	.shown {
		display: flex;
		align-items: center;
		gap: var(--space-2, 0.5rem);
		flex-wrap: wrap;
	}
	.shown code {
		font-size: var(--text-lg, 1.125rem);
		user-select: all;
		word-break: break-all;
	}
</style>
