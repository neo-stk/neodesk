<!--
  A new invite or quick support link, shown once (the server keeps only a
  fingerprint), in the order people pass it on: the link with Copy, Send
  by email when the console can send mail, the short code people type into
  a NeoDesk that is already installed, and last the QR code with its
  caption beside it. A warning when the console is not on HTTPS: the
  person's computer then trusts whatever answers on the network.
-->
<script lang="ts">
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Notice from '#lib/ui/Notice.svelte';
	import QR from '#lib/ui/QR.svelte';
	import ValueField from '#lib/ui/ValueField.svelte';
	import InstallCommands from './InstallCommands.svelte';
	import MailForm from './MailForm.svelte';

	interface Props {
		link: string;
		/** "Invite link" or "Session link" */
		linkLabel?: string;
		/** Raw join code (when provided with showCode, shows copyable one-line install commands) */
		code?: string;
		/** Console origin for install commands (defaults to origin of link) */
		commandBase?: string;
		displayCode: string;
		/** The console is on HTTPS */
		https: boolean;
		/** The console can send mail: Send by email is offered */
		mail: boolean;
		/** The address the form was filled with */
		email?: string;
		/** Already mailed when it was made */
		mailed?: boolean;
		/** Why the mail asked for when it was made did not go out (an error code) */
		mailError?: string;
		/** The short code is for typing into an installed NeoDesk (invites) */
		showCode?: boolean;
		onmail: (to: string) => Promise<void>;
	}

	let {
		link,
		linkLabel = t('onboard.result.link'),
		code = '',
		commandBase = '',
		displayCode,
		https,
		mail,
		email = '',
		mailed = false,
		mailError = '',
		showCode = true,
		onmail
	}: Props = $props();

	let cmdOs = $state<'windows' | 'unix'>('windows');
	const base = $derived.by(() => {
		if (commandBase) return commandBase.replace(/\/+$/, '');
		try {
			return new URL(link).origin;
		} catch {
			return '';
		}
	});
	const winCommand = $derived(
		showCode && code && base ? `irm '${base}/join/${encodeURIComponent(code)}/install.ps1' | iex` : ''
	);
	const unixCommand = $derived(
		showCode && code && base
			? `curl -fsSL '${base}/join/${encodeURIComponent(code)}/install.sh' | sudo sh`
			: ''
	);
</script>

<div class="code-result" aria-live="polite">
	{#if !https}
		<Notice tone="warning" class="insecure" message={t('onboard.result.insecure')} />
	{/if}
	<div class="block">
		<p class="label">{linkLabel}</p>
		<ValueField value={link} label={linkLabel} />
	</div>
	<MailForm offered={mail} {email} {mailed} {mailError} {onmail} />
	{#if showCode}
		<div class="block">
			<p class="label">{t('onboard.result.code')}</p>
			<p class="code" dir="ltr">{displayCode}</p>
			<p class="hint">{t('onboard.result.code_hint')}</p>
		</div>
	{/if}
	{#if winCommand || unixCommand}
		<InstallCommands windows={winCommand} unix={unixCommand} bind:os={cmdOs} />
	{/if}
	<figure class="qr">
		<QR text={link} label={t('onboard.result.qr')} size={128} />
		<figcaption class="hint">{t('onboard.result.qr_caption')}</figcaption>
	</figure>
</div>

<style>
	.code-result {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
	}
	.block {
		display: flex;
		flex-direction: column;
		gap: var(--space-1);
		min-width: 0;
	}
	.label,
	.hint {
		margin: 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.code {
		margin: 0;
		font-family: var(--mono);
		font-size: 1.75rem;
		font-weight: 600;
		letter-spacing: 0.12em;
	}
	/* The QR code with its caption beside it, using the row's width */
	.qr {
		display: flex;
		align-items: center;
		gap: var(--space-4);
		margin: 0;
		padding-top: var(--space-3);
		border-top: 1px solid var(--rule);
	}
	.qr :global(:first-child) {
		flex: none;
	}
	.qr figcaption {
		flex: 1;
		min-width: 0;
	}
</style>
