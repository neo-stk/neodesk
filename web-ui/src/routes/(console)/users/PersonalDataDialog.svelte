<!--
  Export personal data and Erase account (users row menu and the user's
  page, user.personal_data). The server says first what the action asks
  for and whether it may go on (GET /api/users/{id}/personal-data): when
  not, the dialog says why and offers no button. Both ask for the admin's
  own password (and two-factor code, or a passkey in its place), as Sign
  in as does.

  Export downloads one ZIP. Erase shows what goes and what stays without
  the name, asks what becomes of the recordings of the sessions the
  account ran (no default: the admin picks each time), and lists the
  recordings under legal hold that stop it.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { ApiError } from '#lib/api/client.ts';
	import { confirmWithPasskey, PasskeyCancelled, passkeysSupported } from '#lib/api/passkeys.ts';
	import {
		checkPersonalData,
		eraseAccount,
		exportPersonalData,
		heldOf,
		type HeldRecording,
		type PersonalDataCheck,
		type RecordingsChoice
	} from '#lib/api/personalData.ts';
	import type { ConsoleUser } from '#lib/api/users.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import ChoiceList from '#lib/ui/ChoiceList.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import States from '#lib/ui/States.svelte';
	import Time from '#lib/ui/Time.svelte';
	import { createForm, FormError } from '#lib/ui/form.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { saveFile } from '#lib/util/save-file.ts';

	interface Props {
		user: Pick<ConsoleUser, 'id' | 'username'>;
		mode: 'export' | 'erase';
		onclose: () => void;
		/** After an erasure: the account is gone */
		onerased?: () => void;
	}

	let { user, mode, onclose, onerased }: Props = $props();

	let check = $state.raw<PersonalDataCheck | null>(null);
	let checkError = $state<string | null>(null);
	/** Recordings under legal hold, from the check or a refused erasure */
	let held = $state.raw<HeldRecording[]>([]);
	const canPasskey = passkeysSupported();
	let withPasskey = $state(false);
	const passkeyChoice = $derived(!!check?.needs.code && check.needs.passkey && canPasskey);
	const allowed = $derived(
		!!check && (mode === 'export' ? check.export : check.erase).allowed && !held.length
	);
	const refusal = $derived(check ? (mode === 'export' ? check.export : check.erase) : null);

	async function load() {
		checkError = null;
		try {
			check = await checkPersonalData(user.id);
			held = mode === 'erase' ? check.held : [];
			withPasskey = check.needs.code && check.needs.passkey && canPasskey && !check.needs.app;
		} catch (err) {
			checkError = err instanceof ApiError ? err.message : t('errors.server_error');
		}
	}
	$effect(() => {
		untrack(() => void load());
	});

	/** Where the server's refusal of a value goes */
	const FIELD_OF: Record<string, 'password' | 'code' | 'recordings'> = {
		personal_data_password_required: 'password',
		personal_data_wrong_password: 'password',
		personal_data_code_required: 'code',
		personal_data_wrong_code: 'code',
		personal_data_recordings_choice: 'recordings'
	};

	const recordingsCount = $derived(check?.counts.recordings ?? 0);

	const form = createForm({
		initial: { password: '', code: '', recordings: '' as RecordingsChoice | '' },
		validate: (v) => ({
			password: check?.needs.password && !v.password ? t('personal_data.password_required') : undefined,
			code:
				check?.needs.code && !withPasskey && !v.code.trim() ? t('personal_data.code_required') : undefined,
			recordings:
				mode === 'erase' && recordingsCount > 0 && !v.recordings
					? t('personal_data.recordings_choice_required')
					: undefined
		}),
		submit: async (v) => {
			let code = check?.needs.code ? v.code.trim() : undefined;
			if (check?.needs.code && withPasskey) {
				try {
					code = await confirmWithPasskey();
				} catch (err) {
					const message =
						err instanceof PasskeyCancelled
							? t('auth.passkey_cancelled')
							: err instanceof Error
								? err.message
								: '';
					throw new FormError(message || t('auth.passkey_not_accepted'), 'code');
				}
			}
			const proof = { password: check?.needs.password ? v.password : undefined, code };
			try {
				if (mode === 'export') {
					const { blob, filename } = await exportPersonalData(user.id, proof);
					saveFile(blob, filename);
					toast.success(t('personal_data.exported_named', { username: user.username }));
					onclose();
				} else {
					// Nothing to choose without recordings; the server still asks
					const recordings: RecordingsChoice = v.recordings || 'delete';
					await eraseAccount(user.id, { ...proof, recordings });
					toast.success(t('personal_data.erased_named', { username: user.username }));
					onerased?.();
				}
			} catch (err) {
				const list = heldOf(err);
				if (list.length) {
					held = list;
					return;
				}
				const field = err instanceof ApiError && err.code ? FIELD_OF[err.code] : undefined;
				if (field) throw new FormError(err instanceof Error ? err.message : '', field);
				throw err;
			}
		}
	});

	type Line = { key: string; count?: number };
	const goes = $derived.by<Line[]>(() => {
		const c = check?.counts;
		if (!c) return [];
		const lines: Line[] = [
			{ key: 'personal_data.goes_account' },
			{ key: 'personal_data.goes_passkeys', count: c.passkeys },
			{ key: 'personal_data.goes_api_tokens', count: c.api_tokens },
			{ key: 'personal_data.goes_client_sign_ins', count: c.client_sign_ins },
			{ key: 'personal_data.goes_direct_chats', count: c.direct_conversations }
		];
		return lines.filter((l) => l.count === undefined || l.count > 0);
	});
	const stays = $derived.by<Line[]>(() => {
		const c = check?.counts;
		if (!c) return [];
		return [
			{ key: 'personal_data.stays_audit', count: c.audit_entries },
			{ key: 'personal_data.stays_tickets', count: c.tickets },
			{ key: 'personal_data.stays_ticket_comments', count: c.ticket_comments },
			{ key: 'personal_data.stays_chat', count: c.chat_messages },
			{ key: 'personal_data.stays_sessions', count: c.sessions + c.connection_sessions },
			{ key: 'personal_data.stays_other', count: c.other_records }
		].filter((l) => l.count > 0);
	});

	const choices = $derived([
		{
			value: 'delete' as RecordingsChoice,
			title: t('personal_data.recordings_delete', { count: formatNumber(recordingsCount) }),
			description: t('personal_data.recordings_delete_hint')
		},
		{
			value: 'keep' as RecordingsChoice,
			title: t('personal_data.recordings_keep'),
			description: t('personal_data.recordings_keep_hint')
		}
	]);

	const title = $derived(
		mode === 'export'
			? t('personal_data.export_title', { username: user.username })
			: t('personal_data.erase_title', { username: user.username })
	);
</script>

{#snippet lines(items: Line[])}
	<ul class="pd-lines">
		{#each items as l (l.key)}
			<li>
				<span>{t(l.key)}</span>{#if l.count !== undefined}<span class="pd-count">{l.count}</span>{/if}
			</li>
		{/each}
	</ul>
{/snippet}

<Dialog {title} beforeclose={() => !form.busy} {onclose}>
	{#if check === null && !checkError}
		<States kind="loading" />
	{:else if checkError}
		<States kind="error" message={checkError} onretry={() => void load()} />
	{:else if check && held.length}
		<Notice tone="warning" message={t('personal_data.held_intro')} />
		<ul class="pd-held">
			{#each held as h (h.id)}
				<li>
					<span class="pd-held-device">{h.device_name || h.device_id}</span>
					<span class="pd-held-when"><Time value={h.started_at} relative={false} /></span>
					<span class="pd-held-reason"
						>{h.reason
							? t('personal_data.held_reason', { reason: h.reason, by: h.by || '?' })
							: t('personal_data.held_no_reason', { by: h.by || '?' })}</span
					>
				</li>
			{/each}
		</ul>
	{:else if check && refusal && !refusal.allowed}
		<Notice tone="warning" message={refusal.error} />
	{:else if check}
		<form id={form.id} onsubmit={form.onsubmit} novalidate>
			{#if mode === 'export'}
				<p>{t('personal_data.export_intro', { username: user.username })}</p>
				<p class="note">{t('personal_data.export_no_secrets')}</p>
			{:else}
				<p>{t('personal_data.erase_intro', { username: user.username })}</p>
				<section class="pd-part" aria-labelledby="pd-goes-title">
					<h3 id="pd-goes-title">{t('personal_data.goes_title')}</h3>
					{@render lines(goes)}
				</section>
				{#if stays.length}
					<section class="pd-part" aria-labelledby="pd-stays-title">
						<h3 id="pd-stays-title">{t('personal_data.stays_title')}</h3>
						{@render lines(stays)}
					</section>
				{/if}
				{#if check.provider}
					<Notice tone="info" message={t('personal_data.erase_directory', { provider: check.provider })} />
				{/if}
				{#if recordingsCount > 0}
					<section class="pd-part" aria-labelledby="pd-recordings-title">
						<h3 id="pd-recordings-title">{t('personal_data.recordings_title')}</h3>
						<ChoiceList
							{choices}
							labelledby="pd-recordings-title"
							name="pd-recordings"
							bind:value={form.values.recordings}
						/>
						{#if form.errors.recordings}<Notice tone="danger" message={form.errors.recordings} />{/if}
					</section>
				{/if}
			{/if}
			{#if check.needs.password}
				<Field label={t('personal_data.your_password')} error={form.errors.password}>
					{#snippet children(f)}<Input
							{...f}
							type="password"
							autocomplete="current-password"
							data-autofocus={mode === 'export' || undefined}
							bind:value={form.values.password}
						/>{/snippet}
				</Field>
			{/if}
			{#if check.needs.code && withPasskey}
				<p class="note">{t('personal_data.passkey_note')}</p>
				{#if form.errors.code}<Notice tone="danger" message={form.errors.code} />{/if}
				{#if check.needs.app}
					<Button variant="link" onclick={() => (withPasskey = false)}
						>{t('impersonation.use_app_code')}</Button
					>
				{/if}
			{:else if check.needs.code && check.needs.passkey && !check.needs.app}
				<Notice tone="warning" message={t('auth.passkey_unavailable')} />
			{:else if check.needs.code}
				<Field label={t('personal_data.your_code')} error={form.errors.code} width="short">
					{#snippet children(f)}<Input
							{...f}
							inputmode="numeric"
							autocomplete="one-time-code"
							maxlength={6}
							bind:value={form.values.code}
						/>{/snippet}
				</Field>
				{#if passkeyChoice}
					<Button variant="link" onclick={() => (withPasskey = true)}>{t('impersonation.use_passkey')}</Button
					>
				{/if}
			{/if}
			<FormStatus status={form.status} />
		</form>
	{/if}
	{#snippet footer()}
		<Button onclick={onclose} disabled={form.busy}>{t('actions.cancel')}</Button>
		{#if allowed}
			<Button variant={mode === 'erase' ? 'danger' : 'primary'} type="submit" form={form.id} busy={form.busy}
				>{mode === 'erase' ? t('personal_data.erase_action') : t('personal_data.export_action')}</Button
			>
		{/if}
	{/snippet}
</Dialog>

<style>
	form {
		display: flex;
		flex-direction: column;
		gap: var(--space-4);
	}
	p {
		margin: 0;
	}
	.note {
		color: var(--text-muted);
	}
	.pd-part h3 {
		margin: 0 0 var(--space-2);
		font-size: var(--text-md);
	}
	.pd-lines,
	.pd-held {
		margin: 0;
		padding: 0;
		list-style: none;
		border-top: 1px solid var(--rule);
	}
	.pd-lines li,
	.pd-held li {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-1) var(--space-3);
		padding-block: var(--space-2);
		border-bottom: 1px solid var(--rule);
	}
	.pd-lines li > span:first-child,
	.pd-held-device {
		flex: 1 1 12rem;
	}
	.pd-count {
		font-variant-numeric: tabular-nums;
		font-weight: 600;
	}
	.pd-held-device {
		font-weight: var(--strong);
	}
	.pd-held-reason {
		flex-basis: 100%;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.pd-held {
		margin-top: var(--space-3);
	}
</style>
