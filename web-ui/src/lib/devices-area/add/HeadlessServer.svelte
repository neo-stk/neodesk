<!--
  Devices › Add computers › Server (/devices/add?tab=server,
  enrollment.approve): a Linux or Windows server without a desktop gets
  NeoDesk Headless and joins from its command line (A282). The admin picks
  the system, names the account its shell runs as (optional: else the one
  that ran sudo or the elevated prompt), makes an invite link here for one
  server, or, with Device tokens, uses a rollout token for many. Terminal
  and Files then stand where Connect is.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { createInvite } from '#lib/api/onboard.ts';
	import { getSilentInstallSetup, type SilentInstallServer } from '#lib/api/silent-install.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import { tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import CodeBlock from '#lib/ui/CodeBlock.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import SegmentedFilter from '#lib/ui/SegmentedFilter.svelte';
	import {
		INSTALL_COMMANDS,
		RELEASES_URL,
		WINDOWS_INSTALL_COMMANDS,
		enrollCommand,
		isRootUser,
		joinCommand,
		validShellUser,
		type HeadlessSystem
	} from './headless-command.ts';

	let system = $state<HeadlessSystem>('linux');
	let user = $state('');
	let link = $state('');
	let named = $state.raw({ key: '', api: '' });
	let making = $state(false);
	let problem = $state('');
	let server = $state.raw<SilentInstallServer | null>(null);

	const userOk = $derived(!user.trim() || validShellUser(user.trim()));
	const isRoot = $derived(isRootUser(user, system));
	const windows = $derived(system === 'windows');
	const installCommands = $derived(windows ? WINDOWS_INSTALL_COMMANDS : INSTALL_COMMANDS);

	onMount(() => {
		if (!can('enrollment.manage')) return;
		getSilentInstallSetup()
			.then((s) => (server = s.server))
			.catch(() => (server = null));
	});

	async function makeLink() {
		making = true;
		problem = '';
		try {
			const made = await createInvite({
				name: tf('headless.invite_name', 'Server'),
				uses: 1,
				lifetime_hours: 24
			});
			link = made.link;
			named = { key: made.key, api: made.api_server };
		} catch (err) {
			problem = err instanceof Error && err.message ? err.message : tf('errors.server_error', 'Server error');
		} finally {
			making = false;
		}
	}
</script>

<section class="add-tab headless-tab">
	<SegmentedFilter
		label={tf('headless.add_system', 'System')}
		options={[
			{ value: 'linux', label: tf('headless.system_linux', 'Linux') },
			{ value: 'windows', label: tf('headless.system_windows', 'Windows Server') }
		]}
		bind:value={system}
	/>
	<h2>{tf('headless.add_install_title', 'Install NeoDesk Headless')}</h2>
	<p>
		{#if windows}
			{tf(
				'headless.add_install_text_windows',
				'Download the zip for Windows from the NeoDesk release page. In an elevated PowerShell in its folder, unpack it and run its install script. The service starts at once and at every boot.'
			)}
		{:else}
			{tf(
				'headless.add_install_text',
				'Download the package for the server from the NeoDesk release page and install it. The service starts at once and at every boot.'
			)}
		{/if}
		<a href={RELEASES_URL} target="_blank" rel="noopener noreferrer"
			>{tf('headless.add_releases', 'Release page')}</a
		>
	</p>
	{#each installCommands as c (c.system)}
		<p class="system">{tf(c.system, c.label)}</p>
		<CodeBlock code={c.command} />
	{/each}
	<p>
		{tf(
			'headless.add_update_text',
			"NeoDesk Headless doesn't update itself. To update it, install the newer package the same way. The server keeps its ID and stays joined."
		)}
	</p>

	<h2>{tf('headless.add_join_title', 'Join it to this server')}</h2>
	<Field
		label={tf('headless.shell_user_label', 'Account')}
		hint={windows
			? tf(
					'headless.add_user_hint_windows',
					'Terminal and file sessions run with the rights of this account on the server: a local one (admin) or a domain one (CORP\\admin). Left empty: the account that runs the elevated prompt.'
				)
			: tf(
					'headless.add_user_hint',
					'Terminal and file sessions run with the rights of this account on the server. Left empty: the account that runs sudo.'
				)}
	>
		{#snippet children(f)}
			<Input
				{...f}
				bind:value={user}
				maxlength={64}
				autocomplete="off"
				spellcheck="false"
				invalid={!userOk}
			/>
		{/snippet}
	</Field>
	{#if !userOk}
		<Notice tone="danger"
			>{tf('headless.invalid_user', 'Type an account name such as ops, without spaces.')}</Notice
		>
	{:else if isRoot && windows}
		<Notice tone="warning"
			>{tf(
				'headless.add_root_warning_windows',
				'Sessions on this server run as SYSTEM: everyone with Open a shell on devices can change anything on it.'
			)}</Notice
		>
	{:else if isRoot}
		<Notice tone="warning"
			>{tf(
				'headless.add_root_warning',
				'Sessions on this server run as root: everyone with Open a shell on devices can change anything on it.'
			)}</Notice
		>
	{/if}

	<h3>{tf('headless.add_one_server', 'One server: an invite link')}</h3>
	{#if link}
		<CodeBlock code={joinCommand(link, userOk ? user : '', system, named)} />
		<p class="hint">{tf('headless.add_link_hint', 'The link works once, for 24 hours.')}</p>
	{:else}
		<Button flush busy={making} onclick={makeLink}
			>{tf('headless.add_make_link', 'Make an invite link')}</Button
		>
	{/if}
	{#if problem}<Notice tone="danger">{problem}</Notice>{/if}

	{#if server}
		<h3>{tf('headless.add_many_servers', 'Many servers: a rollout token')}</h3>
		<p class="hint">
			{tf(
				'headless.add_token_hint',
				'Make a token for many computers under Add devices, Tokens & codes and put it in place of <token>.'
			)}
		</p>
		<CodeBlock
			code={enrollCommand(
				{ idServer: server.id_server, key: server.key, api: server.api_server, token: '', group: 0 },
				userOk ? user : '',
				system
			)}
		/>
	{/if}
</section>

<style>
	.headless-tab {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
	}
	.headless-tab h2,
	.headless-tab h3,
	.headless-tab p {
		margin: 0;
	}
	.system {
		font-weight: 600;
	}
	.hint {
		color: var(--text-muted);
	}
</style>
