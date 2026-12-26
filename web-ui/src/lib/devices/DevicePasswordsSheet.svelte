<!--
  Device passwords of every computer in a group, folder or organization:
  set them now (a generated password for each computer, or the same typed
  password for all, with a warning) and keep them with a policy. RustDesk
  clients and computers outside the account's scope are left out and
  counted.
-->
<script lang="ts">
	import { bulkSetPasswords, type PasswordTarget } from '#lib/api/devicePassword.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Radio from '#lib/ui/Radio.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import DevicePasswordPolicy from './DevicePasswordPolicy.svelte';
	import { passwordRefusal } from './password-refusal.ts';

	let {
		targetType,
		targetId,
		name,
		onclose
	}: { targetType: Exclude<PasswordTarget, 'device'>; targetId: string; name: string; onclose: () => void } =
		$props();

	const uid = $props.id();
	let mode = $state<'generate' | 'same'>('generate');
	let password = $state('');
	let busy = $state(false);
	let error = $state('');
	let result = $state('');

	async function apply() {
		error = '';
		result = '';
		if (mode === 'same' && password.length < 8) {
			error = t('devices.device_password_error_short');
			return;
		}
		busy = true;
		try {
			const out = await bulkSetPasswords({
				target_type: targetType,
				target_id: targetId,
				mode,
				...(mode === 'same' ? { password } : {})
			});
			password = '';
			const parts = [t('devices.device_password_bulk_done', { count: formatNumber(out.set) })];
			if (out.stock) parts.push(t('devices.device_password_bulk_stock', { count: formatNumber(out.stock) }));
			if (out.outside_scope)
				parts.push(t('devices.device_password_bulk_outside', { count: formatNumber(out.outside_scope) }));
			result = parts.join(' ');
			toast.success(t('devices.device_password_bulk_done', { count: formatNumber(out.set) }));
		} catch (err) {
			error = passwordRefusal(err, t('devices.device_password_save_failed'));
		} finally {
			busy = false;
		}
	}
</script>

<Sheet
	title={t('devices.device_password_bulk_title', { name })}
	subtitle={t('devices.device_password_action_desc')}
	status={error || result}
	statusTone={error ? 'error' : 'neutral'}
	{onclose}
>
	<FormSection title={t('devices.device_password_bulk_now')}>
		<p class="note">{t('devices.device_password_intro')}</p>
		<fieldset class="choices">
			<legend class="sr-only">{t('devices.device_password_bulk_now')}</legend>
			<Radio
				name="{uid}-mode"
				value="generate"
				bind:group={mode}
				label={t('devices.device_password_bulk_each')}
			/>
			<Radio
				name="{uid}-mode"
				value="same"
				bind:group={mode}
				label={t('devices.device_password_bulk_same')}
			/>
		</fieldset>
		{#if mode === 'same'}
			<p class="note" role="alert">{t('devices.device_password_bulk_same_warning')}</p>
			<Field label={t('devices.device_password_new')} hint={t('devices.device_password_new_hint')}>
				{#snippet children(f)}
					<Input {...f} type="password" width="medium" autocomplete="new-password" bind:value={password} />
				{/snippet}
			</Field>
		{/if}
		<div>
			<Button variant="primary" {busy} onclick={() => void apply()}
				>{t('devices.device_password_bulk_apply')}</Button
			>
		</div>
	</FormSection>
	<FormSection title={t('devices.device_password_policy')}>
		<DevicePasswordPolicy {targetType} {targetId} idPrefix="{targetType}-password" />
	</FormSection>
	{#snippet footer()}
		<Button class="sheet-footer-start" onclick={onclose}>{t('actions.close')}</Button>
	{/snippet}
</Sheet>

<style>
	.note {
		margin: 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.choices {
		display: flex;
		flex-direction: column;
		gap: var(--space-2, 0.5rem);
		border: 0;
		padding: 0;
		margin: 0;
	}
</style>
