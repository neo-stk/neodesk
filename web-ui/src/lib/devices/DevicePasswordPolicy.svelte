<!--
  How the server keeps the device passwords of a computer, group, folder
  or organization: a generated password for each computer, a change every
  few days, a change after each session. Saves on its own button; all off
  removes the policy. The ids (idPrefix-generate, -rotate-days,
  -after-session) are what the settings search jumps to.
-->
<script lang="ts">
	import { getPasswordPolicy, savePasswordPolicy, type PasswordTarget } from '#lib/api/devicePassword.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { passwordRefusal } from './password-refusal.ts';

	let {
		targetType,
		targetId,
		idPrefix,
		canEdit = true,
		/** Offer "each computer gets its own" (not for a single computer) */
		offerGenerate = true
	}: {
		targetType: PasswordTarget;
		targetId: string;
		idPrefix: string;
		canEdit?: boolean;
		offerGenerate?: boolean;
	} = $props();

	let generate = $state(false);
	let rotateDays = $state<string>('0');
	let afterSession = $state(false);
	let loaded = $state(false);
	let busy = $state(false);
	let error = $state('');

	$effect(() => {
		const type = targetType;
		const id = targetId;
		let gone = false;
		loaded = false;
		getPasswordPolicy(type, id).then(
			(p) => {
				if (gone) return;
				generate = p?.generate ?? false;
				rotateDays = String(p?.rotate_days ?? 0);
				afterSession = p?.rotate_after_session ?? false;
				loaded = true;
			},
			(err: unknown) => {
				if (!gone) error = passwordRefusal(err, t('errors.server_error'));
			}
		);
		return () => {
			gone = true;
		};
	});

	async function save() {
		const days = Number(rotateDays || '0');
		if (!Number.isInteger(days) || days < 0 || days > 365) {
			error = t('devices.device_password_policy_days_error');
			return;
		}
		busy = true;
		error = '';
		try {
			await savePasswordPolicy({
				target_type: targetType,
				target_id: targetId,
				generate: offerGenerate && generate,
				rotate_days: days,
				rotate_after_session: afterSession
			});
			toast.success(t('devices.device_password_policy_saved'));
		} catch (err) {
			error = passwordRefusal(err, t('devices.device_password_save_failed'));
		} finally {
			busy = false;
		}
	}
</script>

<div class="policy">
	{#if offerGenerate}
		<Checkbox
			id="{idPrefix}-generate"
			label={t('devices.device_password_policy_generate')}
			hint={t('devices.device_password_policy_generate_hint')}
			disabled={!canEdit || !loaded}
			bind:checked={generate}
		/>
	{/if}
	<Field
		id="{idPrefix}-rotate-days"
		label={t('devices.device_password_policy_rotate')}
		hint={t('devices.device_password_policy_rotate_hint')}
	>
		{#snippet children(f)}
			<Input
				{...f}
				type="number"
				min="0"
				max="365"
				width="short"
				disabled={!canEdit || !loaded}
				bind:value={rotateDays}
			/>
		{/snippet}
	</Field>
	<Checkbox
		id="{idPrefix}-after-session"
		label={t('devices.device_password_policy_after_session')}
		hint={t('devices.device_password_policy_after_session_hint')}
		disabled={!canEdit || !loaded}
		bind:checked={afterSession}
	/>
	{#if error}<p class="error" role="alert">{error}</p>{/if}
	{#if canEdit}
		<div>
			<Button flush {busy} disabled={!loaded} onclick={() => void save()}
				>{t('devices.device_password_policy_save')}</Button
			>
		</div>
	{/if}
</div>

<style>
	.policy {
		display: flex;
		flex-direction: column;
		gap: var(--space-3, 0.75rem);
	}
	.error {
		margin: 0;
		color: var(--danger, #b42318);
		font-size: var(--text-sm);
	}
</style>
