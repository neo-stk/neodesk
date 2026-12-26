<!--
  Your account › Passkeys and security keys (#passkeys): the account's
  passkeys (routes/auth/passkey.go), added with the password (or, without
  one, a recent sign-in), named, renamed and removed (with the password,
  or for an account without one a confirmation with a passkey). A passkey is a
  second factor next to the authenticator app, and signs in without a
  password where the authenticator verifies the person. The first passkey
  of an account without a second factor brings recovery codes, shown once;
  "New recovery codes" makes new ones after a confirmation with a passkey.
  New codes stay on the page when the list can't be read again after them.
  Passkeys need the console at a host name over HTTPS; elsewhere the part
  says so and offers nothing.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import {
		addPasskey,
		confirmWithPasskey,
		listPasskeys,
		PasskeyCancelled,
		passkeysSupported,
		removePasskey,
		renamePasskey,
		type PasskeyList
	} from '#lib/api/passkeys.ts';
	import { renewRecoveryCodes } from '#lib/api/settings.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import CodeBlock from '#lib/ui/CodeBlock.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import States from '#lib/ui/States.svelte';
	import Tag from '#lib/ui/Tag.svelte';
	import Time from '#lib/ui/Time.svelte';
	import { confirm, prompt } from '#lib/ui/dialogs.svelte.ts';
	import { ownPasskeys } from './own-passkeys.svelte.ts';

	const supported = passkeysSupported();
	let list = $state<PasskeyList | null>(null);
	let loadError = $state('');
	let adding = $state(false);
	let name = $state('');
	let password = $state('');
	let busy = $state(false);
	let line = $state<{ message: string; tone: 'neutral' | 'ok' | 'error' }>({ message: '', tone: 'neutral' });
	let codes = $state<string[]>([]);

	const errText = (err: unknown, fallback: string) =>
		err instanceof PasskeyCancelled
			? t('auth.passkey_cancelled')
			: err instanceof Error && err.message
				? err.message
				: fallback;

	async function load() {
		try {
			list = await listPasskeys();
			ownPasskeys.count = list.passkeys.length;
			loadError = '';
		} catch (err) {
			loadError = errText(err, t('errors.server_error'));
		}
	}

	$effect(() => {
		untrack(() => void load());
	});

	function startAdd() {
		adding = true;
		name = '';
		password = '';
		codes = [];
		line = { message: '', tone: 'neutral' };
	}

	async function submitAdd(e: SubmitEvent) {
		e.preventDefault();
		if (busy || !list) return;
		if (list.needs_password && !password) {
			line = { message: t('auth.password_required'), tone: 'error' };
			return;
		}
		busy = true;
		line = { message: '', tone: 'neutral' };
		try {
			const res = await addPasskey(name.trim() || t('account.passkey_default_name'), {
				...(list.needs_password ? { password } : {})
			});
			adding = false;
			codes = res.recovery_codes;
			line = { message: t('account.passkey_added'), tone: 'ok' };
			await load();
		} catch (err) {
			line = { message: errText(err, t('auth.passkey_not_accepted')), tone: 'error' };
		} finally {
			password = '';
			busy = false;
		}
	}

	async function newCodes() {
		if (busy) return;
		busy = true;
		line = { message: '', tone: 'neutral' };
		try {
			codes = await renewRecoveryCodes(await confirmWithPasskey());
			await load();
		} catch (err) {
			line = { message: errText(err, t('auth.passkey_not_accepted')), tone: 'error' };
		} finally {
			busy = false;
		}
	}

	async function rename(id: number, current: string) {
		const next = await prompt({
			title: t('account.passkey_rename'),
			label: t('account.passkey_name'),
			value: current,
			required: true,
			confirmLabel: t('actions.save')
		});
		if (next === null || next.trim() === current) return;
		try {
			await renamePasskey(id, next.trim());
			line = { message: t('account.passkey_renamed'), tone: 'ok' };
			await load();
		} catch (err) {
			line = { message: errText(err, t('errors.server_error')), tone: 'error' };
		}
	}

	async function remove(id: number, label: string) {
		if (!list) return;
		let proof: { password?: string; code?: string };
		if (list.needs_password) {
			const password = await prompt({
				title: t('account.passkey_remove_title', { name: label }),
				message: t('account.passkey_remove_message'),
				label: t('settings.current_password'),
				hint: t('account.passkey_password_hint'),
				type: 'password',
				required: true,
				confirmLabel: t('account.passkey_remove')
			});
			if (password === null) return;
			proof = { password };
		} else {
			const ok = await confirm({
				title: t('account.passkey_remove_title', { name: label }),
				message: t('account.passkey_remove_message'),
				confirmLabel: t('account.passkey_remove'),
				danger: true
			});
			if (!ok) return;
			try {
				proof = { code: await confirmWithPasskey() };
			} catch (err) {
				line = { message: errText(err, t('auth.passkey_not_accepted')), tone: 'error' };
				return;
			}
		}
		try {
			await removePasskey(id, proof);
			line = { message: t('account.passkey_removed'), tone: 'ok' };
			await load();
		} catch (err) {
			line = { message: errText(err, t('errors.server_error')), tone: 'error' };
		}
	}
</script>

<section class="section" id="passkeys" aria-labelledby="passkeys-title">
	<h2 id="passkeys-title">{t('account.passkeys')}</h2>
	<p class="section-note">{t('account.passkeys_note')}</p>

	{#if loadError}
		<States kind="error" message={loadError} onretry={() => void load()} />
	{:else if list}
		{#if !supported || !list.available}
			<Notice tone="warning" message={t('auth.passkey_unavailable')} />
		{/if}
		{#if list.required}
			<Notice message={t('account.passkey_required_note')} />
		{/if}
		{#if list.passkeys.length}
			<ul class="passkey-list">
				{#each list.passkeys as p (p.id)}
					<li class="passkey-row">
						<div class="passkey-main">
							<span class="passkey-name">{p.name}</span>
							<span class="passkey-tags">
								<Tag label={p.synced ? t('account.passkey_synced') : t('account.passkey_device_bound')} />
								{#if p.passwordless}<Tag label={t('account.passkey_passwordless')} />{/if}
								{#if p.rp_id !== list.rp_id}<Tag label={p.rp_id} />{/if}
							</span>
							<span class="passkey-meta">
								{t('account.passkey_added_at')}
								<Time value={p.created_at} relative={false} /><span aria-hidden="true">,</span>
								{t('account.passkey_last_used')}
								<Time value={p.last_used_at || null} empty={t('account.passkey_never_used')} />
							</span>
						</div>
						<div class="passkey-actions">
							<Button size="sm" variant="ghost" onclick={() => void rename(p.id, p.name)}
								>{t('account.passkey_rename')}</Button
							>
							<Button size="sm" variant="danger-quiet" onclick={() => void remove(p.id, p.name)}
								>{t('account.passkey_remove')}</Button
							>
						</div>
					</li>
				{/each}
			</ul>
			{#if supported && list.available}
				<p class="passkey-recovery">
					<span>{t('account.passkey_recovery_left', { count: formatNumber(list.recovery_codes_left) })}</span>
					<Button size="sm" variant="ghost" {busy} onclick={() => void newCodes()}
						>{t('account.passkey_new_recovery_codes')}</Button
					>
				</p>
			{/if}
		{:else}
			<p class="passkey-none">{t('account.passkeys_none')}</p>
		{/if}
	{/if}

	{#if codes.length}
		<div class="passkey-codes">
			<Notice tone="warning" message={t('settings.totp_recovery_warning')} />
			<CodeBlock code={codes.join('\n')} title={t('settings.signin.recovery_codes')} />
		</div>
	{/if}

	{#if list && !loadError}
		{#if supported && list.available}
			{#if adding}
				<form class="passkey-add" novalidate onsubmit={submitAdd}>
					<Field
						label={t('account.passkey_name')}
						id="passkey-new-name"
						hint={t('account.passkey_name_hint')}
					>
						{#snippet children(f)}
							<Input {...f} maxlength={64} autocomplete="off" bind:value={name} />
						{/snippet}
					</Field>
					{#if list.needs_password}
						<Field label={t('auth.password')} id="passkey-password" hint={t('account.passkey_password_hint')}>
							{#snippet children(f)}
								<Input {...f} type="password" autocomplete="current-password" bind:value={password} />
							{/snippet}
						</Field>
					{/if}
					<div class="passkey-buttons">
						<Button type="submit" variant="primary" icon="password" {busy}>{t('account.passkey_add')}</Button>
						<Button variant="ghost" onclick={() => (adding = false)}>{t('actions.cancel')}</Button>
					</div>
				</form>
			{:else}
				<div class="passkey-buttons">
					<Button flush icon="add" onclick={startAdd}>{t('account.passkey_add')}</Button>
				</div>
			{/if}
		{/if}
	{/if}
	<FormStatus message={line.message} tone={line.tone} />
</section>

<style>
	/* One row per key between rules, like the console's other lists */
	.passkey-list {
		display: grid;
		max-width: var(--measure);
		margin: 0 0 var(--space-3);
		padding: 0;
		border-top: 1px solid var(--rule);
		list-style: none;
	}
	.passkey-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-2) var(--space-4);
		padding: var(--space-3) 0;
		border-bottom: 1px solid var(--rule);
	}
	.passkey-main {
		display: grid;
		gap: var(--space-1);
		min-width: 0;
	}
	.passkey-name {
		font-weight: var(--strong);
		overflow-wrap: anywhere;
	}
	.passkey-tags {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-1);
	}
	.passkey-meta {
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.passkey-actions,
	.passkey-buttons {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
	.passkey-add,
	.passkey-codes {
		display: grid;
		gap: var(--space-3);
		max-width: var(--measure);
		margin-bottom: var(--space-3);
	}
	.passkey-recovery {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2) var(--space-3);
		max-width: var(--measure);
		color: var(--text-muted);
	}
	.passkey-none {
		color: var(--text-muted);
	}
</style>
