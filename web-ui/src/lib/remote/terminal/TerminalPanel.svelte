<!--
  A terminal session's panel in the viewer (A282): the console's terminal
  widget (lib/ui/Terminal.svelte) on the device's shell, with who the shell
  runs as above it and Files beside it. The widget keeps the scrollback,
  copy and paste, the resize and Reconnect. A device that asks for its
  password gets a password field here; a refusal shows the device's words.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { tf } from '#lib/i18n/i18n.svelte.ts';
	import { onlyTerminals } from '#lib/state/session.svelte.ts';
	import Terminal from '#lib/remote/terminal/Terminal.svelte';
	import Button from '#lib/ui/Button.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import { getShell, type ShellState } from '#lib/api/shell.ts';
	import type { Viewer, ViewerSession } from '../viewer.svelte.ts';
	import { viewerTerminal, type TerminalRefusal } from './connect.ts';

	interface Props {
		viewer: Viewer;
		session: ViewerSession;
		active: boolean;
	}

	let { viewer, session: s, active }: Props = $props();

	let term = $state<{ reconnect(): void; disconnect(): void } | null>(null);
	let shell = $state<ShellState | null>(null);
	/** The device's shell state came (or could not be read): the terminal may start */
	let loaded = $state(false);
	let refusal = $state<TerminalRefusal | null>(null);
	let password = $state('');

	const name = $derived(s.deviceName || s.deviceId);
	// The server says this account has no shell on the device: say so here,
	// before the device is asked (the bridge would refuse it anyway)
	const notAllowed = $derived(shell?.may_shell === false);
	// An account with Open a shell alone opens files only where they are the
	// shell account's: without a desktop, or with nobody signed in
	const filesToo = $derived(
		!notAllowed && (!onlyTerminals() || !!shell?.headless || !!shell?.nobody_signed_in)
	);

	// One connect function for the panel's life: the session and the viewer
	// of a tab don't change
	const connect = $derived(
		viewerTerminal({
			...viewer.terminalConnection(s),
			password: () => s.terminalPassword,
			onRefused: (why) => (refusal = why),
			onOpened: () => (refusal = null)
		})
	);

	onMount(() => {
		// Disconnect in the viewer's bar ends this shell
		s.terminalStop = () => term?.disconnect();
		const ctl = new AbortController();
		getShell(s.deviceId, ctl.signal)
			.then((st) => {
				shell = st;
				if (st.may_shell === false) viewer.terminalState(s, 'error');
			})
			.catch(() => (shell = null))
			.finally(() => (loaded = true));
		return () => {
			ctl.abort();
			s.terminalStop = null;
		};
	});

	function signIn(e: SubmitEvent) {
		e.preventDefault();
		s.terminalPassword = password;
		password = '';
		refusal = null;
		term?.reconnect();
	}
</script>

<div
	class="terminal-panel"
	id="rd-panel-{s.deviceId}"
	role="tabpanel"
	aria-labelledby="rd-tab-{s.deviceId}"
	hidden={!active}
>
	<div class="terminal-head">
		<p class="terminal-who">
			{#if shell?.shell_user}
				{tf('headless.shell_on_as', 'Shell on {name} as {user}', { name, user: shell.shell_user })}
			{:else}
				{tf('headless.shell_on', 'Shell on {name}', { name })}
			{/if}
		</p>
		{#if filesToo}
			<Button size="sm" icon="folder" onclick={() => viewer.openSheet('files')}
				>{tf('headless.files', 'Files')}</Button
			>
		{/if}
	</div>

	{#if refusal?.kind === 'password'}
		<form class="terminal-password" onsubmit={signIn}>
			<Notice tone={refusal.wrong ? 'danger' : 'info'}>
				{refusal.wrong
					? tf('headless.password_wrong', 'The device password is wrong. Try again.')
					: tf('headless.password_asked', 'This device asks for its password for a shell.')}
			</Notice>
			<label class="terminal-password-row">
				<span>{tf('headless.device_password', 'Device password')}</span>
				<Input type="password" bind:value={password} autocomplete="off" required />
				<Button type="submit" variant="primary">{tf('headless.connect', 'Connect')}</Button>
			</label>
		</form>
	{:else if refusal?.kind === 'refused'}
		<Notice tone="danger">{refusal.message}</Notice>
	{/if}

	{#if notAllowed}
		<Notice tone="danger"
			>{tf('headless.no_shell_permission', "Your account can't open a shell on this device.")}</Notice
		>
	{:else if loaded}
		<div class="terminal-body">
			<Terminal
				bind:this={term}
				label={tf('headless.terminal_label', 'Shell on {name}', { name })}
				{connect}
				focusOnOpen={active}
				onstatechange={(state) => viewer.terminalState(s, state)}
			/>
		</div>
	{/if}
</div>

<style>
	.terminal-panel {
		position: absolute;
		inset: 0;
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
		padding: var(--space-3);
		overflow: auto;
		/* The console's page colours, over the viewer's black letterbox */
		background: var(--bg);
		color: var(--text);
	}
	.terminal-panel[hidden] {
		display: none;
	}
	.terminal-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2) var(--space-3);
	}
	.terminal-who {
		margin: 0;
		margin-inline-end: auto;
		font-weight: var(--strong);
	}
	.terminal-password {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
	}
	.terminal-password-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
	}
	.terminal-body {
		flex: 1 1 auto;
		min-height: 0;
	}
</style>
