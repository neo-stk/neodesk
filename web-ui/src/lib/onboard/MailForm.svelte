<!--
  Send a link by email: the address, Send, and what became of it. The
  address typed stays when the link changes, the message about the last one
  goes.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { ApiError } from '#lib/api/client.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Input from '#lib/ui/Input.svelte';
	import { ICONS } from '#lib/util/icons.ts';

	interface Props {
		/** What is sent, its id */
		about?: string;
		/** The console can send mail; without it only a message from before shows */
		offered?: boolean;
		/** The address the form starts with */
		email?: string;
		/** Already mailed to `email` when it was made */
		mailed?: boolean;
		/** Why the mail asked for when it was made did not go out (an error code) */
		mailError?: string;
		onmail: (to: string) => Promise<void>;
	}
	let { about = '', offered = true, email = '', mailed = false, mailError = '', onmail }: Props = $props();

	let to = $state('');
	let touched = false;
	let sending = $state(false);
	let status = $state<{ message: string; tone: 'neutral' | 'ok' | 'error' }>({
		message: '',
		tone: 'neutral'
	});

	$effect(() => {
		if (!touched) to = email;
	});
	$effect(() => {
		void about;
		if (mailed) status = { message: t('onboard.result.mailed', { to: email }), tone: 'ok' };
		else if (mailError) status = { message: t(`onboard.errors.${mailError}`), tone: 'error' };
		else untrack(() => (status = { message: '', tone: 'neutral' }));
	});

	async function send(e: SubmitEvent) {
		e.preventDefault();
		const address = to.trim();
		if (!address || sending) return;
		sending = true;
		status = { message: t('onboard.result.sending'), tone: 'neutral' };
		try {
			await onmail(address);
			status = { message: t('onboard.result.mailed', { to: address }), tone: 'ok' };
		} catch (err) {
			const code = err instanceof ApiError ? err.code : null;
			status = {
				message: code ? t(`onboard.errors.${code}`) : t('onboard.result.mail_failed'),
				tone: 'error'
			};
		} finally {
			sending = false;
		}
	}
</script>

{#if offered}
	<form class="mail-form" onsubmit={send} novalidate>
		<Field label={t('onboard.result.mail_to')}>
			{#snippet children(f)}
				<Input
					{...f}
					type="email"
					width="host"
					autocomplete="off"
					bind:value={to}
					oninput={() => (touched = true)}
				/>
			{/snippet}
		</Field>
		<Button type="submit" icon={ICONS.send} busy={sending} disabled={!to.trim()}
			>{t('onboard.result.send')}</Button
		>
	</form>
{/if}
<FormStatus message={status.message} tone={status.tone} />

<style>
	/* The address field takes the row; Send sits at its end */
	.mail-form {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-end;
		gap: var(--space-2) var(--space-3);
	}
	.mail-form :global(.form-group) {
		flex: 1 1 14rem;
		min-width: 0;
		margin-bottom: 0;
	}
</style>
