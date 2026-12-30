<!--
  The account a device without a desktop, or a managed Mac nobody is signed
  in on, runs its shell as (A283): the one it was joined with, or one set
  here. Empty goes back to the join's.
  Root only on a device joined to take root; the server says so.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import States from '#lib/ui/States.svelte';
	import { ApiError } from '#lib/api/client.ts';
	import { getShell, setShellUser, type ShellState } from '#lib/api/shell.ts';
	import { formatWords } from '#lib/i18n/format.ts';
	import { deviceLabel, opensSignedOutShell, type DeviceLike } from '../model.ts';

	let { device, settle }: { device: DeviceLike; settle: (done: true | null) => void } = $props();

	const formId = $props.id();
	let shell = $state<ShellState | null>(null);
	let user = $state('');
	let busy = $state(false);
	let problem = $state('');
	let unreadable = $state(false);

	function load() {
		unreadable = false;
		getShell(device.id)
			.then((st) => {
				shell = st;
				user = st.console_user;
			})
			.catch(() => (unreadable = true));
	}
	onMount(load);

	function refusal(err: unknown): string {
		const code =
			err instanceof ApiError ? String((err.data as { error?: unknown } | undefined)?.error ?? '') : '';
		if (code === 'root_not_allowed' && shell?.managed_mac)
			return tf(
				'headless.mac_root_not_allowed',
				"This Mac doesn't run a shell as root. Install its service again with --allow-root-shell to allow it."
			);
		if (code === 'root_not_allowed')
			return tf(
				'headless.root_not_allowed',
				"This computer doesn't run a shell as root. Join it again with --shell-user root to allow it."
			);
		if (code === 'invalid_user')
			return tf('headless.invalid_user', 'Type an account name such as ops, without spaces.');
		return err instanceof Error && err.message ? err.message : tf('errors.server_error', 'Server error');
	}

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		// An empty name removes the account: only what the stored one was changed to goes out
		if (!shell) return;
		busy = true;
		problem = '';
		try {
			await setShellUser(device.id, user.trim());
			settle(true);
		} catch (err) {
			problem = refusal(err);
		} finally {
			busy = false;
		}
	}
</script>

<Dialog title={tf('headless.shell_user_title', 'Shell user')} onclose={() => settle(null)}>
	<form id={formId} onsubmit={submit} novalidate>
		<p class="effect">
			{#if opensSignedOutShell(device)}
				{tf(
					'headless.mac_effect',
					'While nobody is signed in, terminal and file sessions on {device} run with the rights of this account.',
					{ device: deviceLabel(device) }
				)}
			{:else}
				{tf(
					'headless.shell_user_effect',
					'Terminal and file sessions on {device} run with the rights of this account.',
					{ device: deviceLabel(device) }
				)}
			{/if}
		</p>
		{#if shell?.managed_mac}
			<p class="effect">
				{shell.reported_user
					? tf('headless.mac_named', 'Named on the Mac: {user}. Used when this is empty.', {
							user: shell.reported_user
						})
					: tf('headless.mac_named_none', 'No account is named on the Mac.')}
			</p>
		{:else if shell}
			<p class="effect">
				{shell.reported_user
					? tf('headless.shell_user_joined', 'Joined with: {user}', { user: shell.reported_user })
					: tf('headless.shell_user_joined_none', 'Joined without a shell user.')}
			</p>
		{/if}
		<Field
			label={tf('headless.shell_user_label', 'Account')}
			hint={opensSignedOutShell(device)
				? undefined
				: tf('headless.shell_user_hint', 'Leave empty to use the account the computer was joined with.')}
		>
			{#snippet children(f)}
				<Input
					{...f}
					bind:value={user}
					maxlength={64}
					autocomplete="off"
					spellcheck="false"
					readonly={!shell}
				/>
			{/snippet}
		</Field>
		{#if shell?.signed_out && !shell.signed_out.allowed}
			<p class="effect">
				{shell.signed_out.blocked_by.length
					? tf(
							'headless.mac_blocked',
							"Off, because these organizations of this Mac haven't switched it on: {orgs}",
							{ orgs: formatWords(shell.signed_out.blocked_by.map((org) => org.name ?? '')) }
						)
					: tf(
							'headless.mac_off',
							'Off until every organization of this Mac switches on terminal and files while nobody is signed in.'
						)}
			</p>
		{/if}
		{#if unreadable}
			<States
				kind="error"
				message={tf('headless.shell_unreadable', 'Could not read the shell settings.')}
				onretry={load}
			/>
		{/if}
		{#if problem}<Notice tone="danger">{problem}</Notice>{/if}
	</form>
	{#snippet footer()}
		<Button onclick={() => settle(null)}>{tf('actions.cancel', 'Cancel')}</Button>
		<Button variant="primary" type="submit" form={formId} {busy} disabled={!shell}
			>{tf('actions.save', 'Save')}</Button
		>
	{/snippet}
</Dialog>

<style>
	.effect {
		margin: 0 0 var(--space-3);
	}
</style>
