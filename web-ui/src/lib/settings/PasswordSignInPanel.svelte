<!--
  Settings › Single sign-on › Password sign-in (A286): a super admin turns
  password sign-in off for everyone once SAML or OIDC is on and a single
  sign-on worked in their own session (a SAML test, or a sign-in through
  the provider). Passkeys keep signing in unless they are turned off
  separately. The part says plainly, before the switch, what happens when
  the identity provider is down: only someone with a shell on the server
  turns password sign-in back on, with the command shown here.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { getPasswordSignIn, setPasswordSignIn, type PasswordSignIn } from '#lib/api/saml.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import CodeBlock from '#lib/ui/CodeBlock.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import States from '#lib/ui/States.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';

	/** The way back in, as the docs give it for every install */
	const RESTORE_COMMAND = 'neodesk-server password-sign-in on';

	let info = $state<PasswordSignIn | null>(null);
	let loadError = $state('');
	let busy = $state(false);
	let line = $state<{ message: string; tone: 'neutral' | 'ok' | 'error' }>({ message: '', tone: 'neutral' });

	async function load() {
		try {
			info = await getPasswordSignIn();
			loadError = '';
		} catch (err) {
			loadError = err instanceof Error && err.message ? err.message : t('errors.server_error');
		}
	}

	$effect(() => {
		untrack(() => void load());
	});

	async function change(off: boolean) {
		if (busy) return;
		if (off) {
			const ok = await confirm({
				title: t('settings.saml_password_off_confirm_title'),
				message: t('settings.saml_password_off_confirm', { command: RESTORE_COMMAND }),
				confirmLabel: t('settings.saml_password_off_button'),
				danger: true
			});
			if (!ok) return;
		}
		busy = true;
		line = { message: '', tone: 'neutral' };
		try {
			await setPasswordSignIn(off);
			await load();
			line = {
				message: off ? t('settings.saml_password_is_off') : t('settings.saml_password_is_on'),
				tone: 'ok'
			};
		} catch (err) {
			line = {
				message: err instanceof Error && err.message ? err.message : t('errors.server_error'),
				tone: 'error'
			};
		} finally {
			busy = false;
		}
	}
</script>

<section class="section" id="password-signin" aria-labelledby="password-signin-title">
	<h2 id="password-signin-title">{t('settings.saml_password_title')}</h2>
	<p class="section-note">{t('settings.saml_password_note')}</p>
	{#if loadError}
		<States kind="error" message={loadError} onretry={() => void load()} />
	{:else if !info}
		<States kind="loading" />
	{:else}
		<Notice tone="warning" message={t('settings.saml_password_way_back')} />
		<CodeBlock code={RESTORE_COMMAND} title={t('settings.saml_password_command')} />
		{#if info.off}
			<p>{t('settings.saml_password_is_off')}</p>
			<div>
				<Button flush {busy} onclick={() => void change(false)}
					>{t('settings.saml_password_on_button')}</Button
				>
			</div>
		{:else}
			<p>{t('settings.saml_password_is_on')}</p>
			{#if !info.may_turn_off}
				<p class="section-note" id="password-signin-why">
					{t(`settings.saml_password_off_${info.why || 'role'}`)}
				</p>
			{/if}
			<div>
				<Button
					variant="danger"
					{busy}
					disabled={!info.may_turn_off}
					aria-describedby={info.may_turn_off ? undefined : 'password-signin-why'}
					onclick={() => void change(true)}>{t('settings.saml_password_off_button')}</Button
				>
			</div>
		{/if}
		<FormStatus message={line.message} tone={line.tone} />
	{/if}
</section>

<style>
	#password-signin {
		display: grid;
		gap: var(--space-3);
		max-width: var(--measure);
	}
</style>
