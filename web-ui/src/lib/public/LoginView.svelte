<!--
  The sign-in page (views/login.ejs, desktop-login.ejs, public/js/login.js,
  desktop-login.js). One form for password and directory (LDAP) accounts:
  the server decides which; a second step for the two-factor code or a
  recovery code, or, where the server requires two-factor sign-in and the
  account has none, its set-up and the recovery codes before the sign-in
  ends; where an admin asks for a new password, a step that sets it
  (after the code, before a mandatory set-up); single sign-on (OIDC)
  below when it is on, and started
  right away when the admin prefers it (not with ?autoLaunch=0). After
  sign-in the browser goes to ?return= when it is a console path (R3).

  ?desktop=1 (or the old desktop mode's cookie) is the compact sign-in:
  no promo panel, no single sign-on, no "Remember me". It no longer lists
  the server's accounts (S4); the browser's saved sign-ins fill the
  username. ?username= fills the username field (the user's page's
  "Copy sign-in link"); it only fills it.

  Passkeys: "Sign in with a passkey" signs in without a user name or
  password where the browser offers passkeys; in the second step a passkey
  works next to the app's code (the server names what the account can
  use); a role an admin requires a passkey of adds one before the sign-in
  ends.

  The single sign-on buttons (SAML, OIDC) show the icon set for them in
  Settings, when there is one, before their label.

  SAML: a button to the identity provider when it is on. While a super
  admin has turned password sign-in off (A286), the password form is not
  shown: single sign-on and passkeys sign in.
-->
<script lang="ts">
	import { onMount, tick, untrack } from 'svelte';
	import { ApiError, setCsrfToken } from '#lib/api/client.ts';
	import { saveLanguage } from '#lib/api/console.ts';
	import { addPasskey, PasskeyCancelled, passkeysSupported, signInWithPasskey } from '#lib/api/passkeys.ts';
	import { passwordResetAvailable } from '#lib/api/passwordlinks.ts';
	import { getSamlStatus, samlStartUrl, type SamlStatus } from '#lib/api/saml.ts';
	import {
		changeRequiredPassword,
		completeSetup,
		enableRequiredTotp,
		getLoginPage,
		getOidcStatus,
		oidcStartUrl,
		setupRequiredTotp,
		signIn,
		verifyTotp,
		type LoginPage,
		type OidcStatus,
		type RequiredTotpSetup,
		type SignInResult
	} from '#lib/api/signin.ts';
	import { i18n, switchLanguage, t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import PasswordField from '#lib/people/PasswordField.svelte';
	import { passwordProblem } from '#lib/people/users.ts';
	import LanguageMenu from '#lib/shell/LanguageMenu.svelte';
	import { a11y } from '#lib/shell/a11y.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import { buttonIconSrc } from '#lib/util/button-icon.ts';
	import AttestBadge from './AttestBadge.svelte';
	import LoginBrand from './LoginBrand.svelte';
	import PromoPanel from './PromoPanel.svelte';
	import { clientFingerprint } from './fingerprint.ts';
	import {
		autoStartsSso,
		codeDigits,
		ENDED_BY,
		oidcErrorText,
		signInErrorText,
		type LoginQuery
	} from './login.ts';
	import { poweredByShown } from './powered-by.ts';
	import { safeReturnPath } from './returnUrl.ts';

	interface Props {
		page: LoginPage;
		query: LoginQuery;
		/** Leave the page (tests pass their own) */
		go?: (url: string, replace?: boolean) => void;
	}

	let {
		page = $bindable(),
		query,
		go = (url, replace) => (replace ? location.replace(url) : location.assign(url))
	}: Props = $props();

	const uid = $props.id();
	/** How a recovery code looks; a format, not text to translate */
	const RECOVERY_FORMAT = 'XXXX-XXXX';
	const compact = $derived(query.desktop || page.desktop_mode);
	/** This server's address, under the title when the admin set no subtitle */
	const host = typeof location !== 'undefined' ? location.host : '';
	const mode = $derived(compact ? 'classic' : page.branding.login_promo_mode);

	let step = $state<'password' | 'totp' | 'change' | 'setup' | 'passkey-setup' | 'codes'>('password');
	/** First-run VM appliance setup fields */
	let setupUsername = $state('admin');
	let setupPassword = $state('');
	let setupConfirm = $state('');
	const SETUP_CODE_FORMAT = 'XXXX-XXXX';
	let setupCode = $state('');
	let setupCodeInput = $state<HTMLInputElement | null>(null);
	/** The browser can use passkeys on this page */
	const canPasskey = passkeysSupported();
	/** What the account can give as its second factor; servers before passkeys name none */
	let methods = $state<string[]>(['totp', 'recovery']);
	const totpOffered = $derived(methods.includes('totp'));
	const passkeyOffered = $derived(canPasskey && methods.includes('passkey'));
	const recoveryOffered = $derived(methods.includes('recovery'));
	/** The name of the passkey a role requires, added during the sign-in */
	let passkeyName = $state('');
	/** The new password an admin asked for, twice */
	let newPassword = $state('');
	let newAgain = $state('');
	let changeError = $state<{ password?: string; again?: string }>({});
	/** The mandatory set-up's secret and QR code, and what its first code answered */
	let setup = $state<RequiredTotpSetup | null>(null);
	let recoveryCodes = $state<string[]>([]);
	let afterCodes = $state<string | undefined>(undefined);
	// The QR code comes as a data URL from the server; anything else is not shown
	const qrSrc = $derived(
		setup && /^data:image\/(png|svg\+xml|jpeg|gif);base64,/i.test(setup.qr_code) ? setup.qr_code : ''
	);
	let useRecovery = $state(false);
	/** ?username= fills it (a sign-in link from the user's page) */
	// The demo signs in without typing: both fields are filled
	let username = $state(untrack(() => (__ND_DEMO__ ? 'admin' : (query.username ?? ''))));
	let password = $state(__ND_DEMO__ ? 'demo' : '');
	let remember = $state(false);
	let shown = $state(false);
	let code = $state('');
	let recovery = $state('');
	let busy = $state(false);
	let error = $state('');
	let missing = $state<'username' | 'password' | 'code' | null>(null);
	let oidc = $state<OidcStatus | null>(null);
	let saml = $state<SamlStatus | null>(null);
	/** The password form works; servers before the switch say nothing: it does */
	const passwordOn = $derived(saml?.password_signin !== false);
	/** Off to the identity provider ("Prefer SSO"): the form is hidden meanwhile */
	let leaving = $state(false);
	/** The console can send mail, so Forgot password is offered */
	let resetAvailable = $state(false);
	let languageError = $state('');

	let usernameInput = $state<HTMLInputElement | null>(null);
	let passwordInput = $state<HTMLInputElement | null>(null);
	let codeInput = $state<HTMLInputElement | null>(null);
	let recoveryInput = $state<HTMLInputElement | null>(null);

	const fingerprint = clientFingerprint();
	const ssoHref = $derived(oidcStartUrl(query.returnPath));
	const ssoLabel = $derived(
		oidc?.display_name ? t('auth.login_sso_with', { provider: oidc.display_name }) : t('auth.login_sso')
	);

	// The old page's body classes: /css/branding.css paints the sign-in wallpaper and the promo picture through them
	$effect(() => {
		const classes = ['login-page', compact ? 'desktop-login' : `login-layout-${mode}`];
		document.body.classList.add(...classes);
		return () => document.body.classList.remove(...classes);
	});

	onMount(() => {
		if (query.oidcError) error = oidcErrorText(query.oidcError);
		if (page.setup_needed) {
			setupCodeInput?.focus();
			return;
		}
		// The old page's autofocus: the username first, the password when the link filled the name
		(username ? passwordInput : usernameInput)?.focus();
		if (compact) return;
		const ctrl = new AbortController();
		passwordResetAvailable(ctrl.signal).then(
			(available) => (resetAvailable = available),
			() => undefined
		);
		getSamlStatus(ctrl.signal).then(
			(status) => (saml = status),
			() => undefined
		);
		getOidcStatus(ctrl.signal)
			.then((status) => {
				oidc = status;
				if (autoStartsSso(status, query)) {
					leaving = true;
					go(oidcStartUrl(query.returnPath), true);
				}
			})
			.catch(() => {
				/* No single sign-on button; the password form works without it */
			});
		return () => ctrl.abort();
	});

	function done(redirect: string | undefined) {
		// The server checked ?return= too; the page follows only a path it also accepts
		go(safeReturnPath(redirect) ?? query.returnPath ?? '/');
	}

	async function submitFirstRunSetup(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		error = '';
		const name = setupUsername.trim();
		const codeVal = setupCode.trim();
		if (!name) {
			error = t('setup.invalid_username');
			return;
		}
		if (!setupPassword) {
			error = tf('auth.enter_password', 'Enter your password.');
			return;
		}
		if (setupPassword !== setupConfirm) {
			error = t('setup.password_mismatch');
			return;
		}
		if (!codeVal) {
			error = t('setup.invalid_code');
			setupCodeInput?.focus();
			return;
		}
		busy = true;
		let made = false;
		try {
			await completeSetup({ username: name, password: setupPassword, setup_code: codeVal });
			made = true;
			const res = await signIn({
				username: name,
				password: setupPassword,
				client_fingerprint: fingerprint,
				...(query.returnPath ? { return: query.returnPath } : {})
			});
			busy = false;
			await nextStep(res);
		} catch (err) {
			busy = false;
			error = signInErrorText(err, made ? 'auth.login_failed' : 'setup.failed');
			// The account exists: from here on only signing in helps
			if (made || (err instanceof ApiError && err.code === 'setup_already_done')) {
				username = name;
				password = setupPassword;
				page = { ...page, setup_needed: false };
				await tick();
				passwordInput?.focus();
			}
		}
	}

	async function submitPassword(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		error = '';
		const name = username.trim();
		missing = !name ? 'username' : !password ? 'password' : null;
		if (missing) {
			// Name the field that is empty (WCAG 3.3.3)
			error =
				missing === 'username'
					? tf('auth.enter_username', 'Enter your username.')
					: tf('auth.enter_password', 'Enter your password.');
			(missing === 'username' ? usernameInput : passwordInput)?.focus();
			return;
		}
		busy = true;
		try {
			const res = await signIn({
				username: name,
				password,
				...(compact || page.remember_me_off ? {} : { remember }),
				client_fingerprint: fingerprint,
				...(query.returnPath ? { return: query.returnPath } : {})
			});
			busy = false;
			await nextStep(res);
		} catch (err) {
			busy = false;
			error = signInErrorText(err, 'auth.login_failed');
			await tick();
			passwordInput?.select();
			passwordInput?.focus();
		}
	}

	/** Goes on with what a step's answer asks for, or leaves the page when the sign-in is done */
	async function nextStep(res: SignInResult) {
		if (res.totp_required) {
			methods = res.methods ?? ['totp', 'recovery'];
			await showTotp();
		} else if (res.password_change_required) {
			showChange();
		} else if (res.passkey_setup_required) {
			showPasskeySetup();
		} else if (res.totp_setup_required) {
			await showSetup();
		} else {
			done(res.redirect);
		}
	}

	/** The passkey error worth a sentence; a closed browser dialog says that it was closed */
	function passkeyError(err: unknown, fallbackKey: string): string {
		if (err instanceof PasskeyCancelled) return t('auth.passkey_cancelled');
		return signInErrorText(err, fallbackKey);
	}

	/** Signs in with a passkey: without a user name, or as the second step after the password */
	async function usePasskey(second: boolean) {
		if (busy) return;
		error = '';
		missing = null;
		busy = true;
		try {
			const res = await signInWithPasskey({
				...(second ? { step: 'second' as const } : {}),
				client_fingerprint: fingerprint,
				...(query.returnPath ? { return: query.returnPath } : {})
			});
			busy = false;
			await nextStep({ ...res, totp_required: false });
		} catch (err) {
			busy = false;
			error = passkeyError(err, 'auth.passkey_not_accepted');
		}
	}

	/** The account's role must sign in with a passkey: it adds one before the sign-in ends */
	function showPasskeySetup() {
		step = 'passkey-setup';
		passkeyName = '';
		error = '';
		missing = null;
	}

	async function submitPasskeySetup(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		error = '';
		const name = passkeyName.trim() || t('account.passkey_default_name');
		busy = true;
		try {
			const res = await addPasskey(name, {
				anonymous: true,
				...(query.returnPath ? { return: query.returnPath } : {})
			});
			busy = false;
			if (res.recovery_codes.length > 0) {
				recoveryCodes = res.recovery_codes;
				afterCodes = res.redirect;
				step = 'codes';
				return;
			}
			done(res.redirect);
		} catch (err) {
			busy = false;
			error = passkeyError(err, 'auth.passkey_not_accepted');
		}
	}

	async function showTotp() {
		step = 'totp';
		// Only recovery codes left to offer (a passkey this browser can't use): straight to them
		useRecovery =
			!methods.includes('totp') &&
			!(canPasskey && methods.includes('passkey')) &&
			methods.includes('recovery');
		code = '';
		recovery = '';
		error = '';
		missing = null;
		await tick();
		codeInput?.focus();
	}

	/** An admin asks for a new password: it is set before the sign-in ends */
	function showChange() {
		step = 'change';
		newPassword = '';
		newAgain = '';
		changeError = {};
		error = '';
		missing = null;
	}

	async function submitChange(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		error = '';
		const problem = passwordProblem(newPassword, true);
		changeError = {
			password: problem ? t(problem) : undefined,
			again: !problem && newAgain !== newPassword ? t('password_link.passwords_differ') : undefined
		};
		if (changeError.password || changeError.again) return;
		busy = true;
		try {
			const res = await changeRequiredPassword({
				new_password: newPassword,
				confirm_password: newAgain,
				...(query.returnPath ? { return: query.returnPath } : {})
			});
			busy = false;
			await nextStep(res);
		} catch (err) {
			busy = false;
			error = signInErrorText(err, 'auth.login_failed');
		}
	}

	/** Two-factor sign-in is mandatory and the account has none: its set-up comes first */
	async function showSetup() {
		step = 'setup';
		code = '';
		error = '';
		missing = null;
		setup = null;
		try {
			setup = await setupRequiredTotp();
		} catch (err) {
			error = signInErrorText(err, 'auth.login_failed');
		}
		await tick();
		codeInput?.focus();
	}

	async function submitSetup(e?: SubmitEvent) {
		e?.preventDefault();
		if (busy) return;
		error = '';
		const value = codeDigits(code);
		if (value.length !== 6) {
			missing = 'code';
			error = t('auth.totp_enter_code');
			codeInput?.focus();
			return;
		}
		missing = null;
		busy = true;
		try {
			const res = await enableRequiredTotp({
				code: value,
				...(query.returnPath ? { return: query.returnPath } : {})
			});
			busy = false;
			recoveryCodes = res.recovery_codes;
			afterCodes = res.redirect;
			step = 'codes';
		} catch (err) {
			busy = false;
			error = signInErrorText(err, 'auth.totp_invalid_code');
			code = '';
			await tick();
			codeInput?.focus();
		}
	}

	async function backToPassword() {
		step = 'password';
		code = '';
		recovery = '';
		error = '';
		missing = null;
		await tick();
		passwordInput?.focus();
	}

	async function toggleRecovery() {
		useRecovery = !useRecovery;
		error = '';
		missing = null;
		await tick();
		(useRecovery ? recoveryInput : codeInput)?.focus();
	}

	async function submitTotp(e?: SubmitEvent) {
		e?.preventDefault();
		if (busy) return;
		error = '';
		const value = useRecovery ? recovery.trim() : codeDigits(code);
		if (useRecovery ? !value : value.length !== 6) {
			missing = 'code';
			error = useRecovery ? t('auth.totp_enter_recovery') : t('auth.totp_enter_code');
			(useRecovery ? recoveryInput : codeInput)?.focus();
			return;
		}
		missing = null;
		busy = true;
		try {
			const res = await verifyTotp({
				...(useRecovery ? { recovery_code: value } : { code: value }),
				client_fingerprint: fingerprint,
				...(query.returnPath ? { return: query.returnPath } : {})
			});
			busy = false;
			await nextStep({ ...res, totp_required: false });
		} catch (err) {
			busy = false;
			error = signInErrorText(err, 'auth.totp_invalid_code');
			if (!useRecovery) code = '';
			await tick();
			(useRecovery ? recoveryInput : codeInput)?.focus();
		}
	}

	/* Digits only; the sixth one sends the code (typed or pasted). No
	   maxlength: a pasted "123 456" would lose its last digit to it before
	   the space is dropped (WCAG 3.3.8). */
	function oncodeinput(e: Event) {
		const digits = codeDigits((e.currentTarget as HTMLInputElement).value);
		if (digits !== code) code = digits;
		if (digits.length === 6) void (step === 'setup' ? submitSetup() : submitTotp());
	}

	async function changeLanguage(next: string) {
		if (!next || next === i18n.lang) return;
		languageError = '';
		try {
			await switchLanguage(next, saveLanguage);
			// The badge's tier names come translated from the server
			const fresh = await getLoginPage();
			setCsrfToken(fresh.csrf_token);
			page = fresh;
		} catch {
			// The strings switched but the page's own values didn't reload: nothing to say
			if (i18n.lang !== next) languageError = t('errors.language_change_failed');
		}
	}
</script>

<!-- A single sign-on button's own icon, set in Settings; the label names the provider -->
{#snippet ssoIcon(icon: string | undefined)}
	{@const src = buttonIconSrc(icon)}
	{#if src}<img class="sso-icon" {src} alt="" />{/if}
{/snippet}

<svelte:head>
	<title>{t('auth.login_title')} - {page.app_name}</title>
</svelte:head>

<div class={['login-root', compact && 'is-compact']}>
	{#if !compact && (mode === 'single' || mode === 'slides')}
		<PromoPanel {mode} slides={page.branding.login_slides} />
	{/if}

	<main class="login-main">
		<div class="login-box">
			<LoginBrand branding={page.branding} appName={page.app_name} />

			<h1 class="login-title">
				{#if page.setup_needed}
					{t('setup.title')}
				{:else}
					{compact ? t('auth.login_title') : page.branding.login_title || t('auth.login_title')}
				{/if}
			</h1>
			{#if page.setup_needed}
				<p class="login-subtitle">{t('setup.intro')}</p>
			{:else if !compact && page.branding.login_subtitle}
				<p class="login-subtitle">{page.branding.login_subtitle}</p>
			{:else if host}
				<!-- Which server this is, for people who sign in to more than one -->
				<p class="login-subtitle">{host}</p>
			{/if}

			{#if __ND_DEMO__}
				<Notice
					class="login-notice"
					role="status"
					message={tf(
						'demo.login_hint',
						'This is a demo. Click Sign in, no password needed. Nothing you change leaves your browser.'
					)}
				/>
			{/if}
			{#if query.expired && !error}
				<Notice
					class="login-notice"
					role="status"
					message={t(query.endedBy ? ENDED_BY[query.endedBy] : 'auth.session_expired')}
				/>
			{/if}
			{#if error}
				<Notice class="login-notice" tone="danger" role="alert" message={error} />
			{/if}

			{#if leaving}
				<p class="login-leaving" role="status">
					{tf('auth.sso_redirecting', 'Opening the sign-in of your organisation…')}
				</p>
			{:else if page.setup_needed}
				<form class="login-form" novalidate onsubmit={submitFirstRunSetup}>
					<Field label={t('setup.code')} hint={t('setup.code_hint')} id="setup-code">
						{#snippet children(f)}
							<Input
								{...f}
								name="setup_code"
								autocomplete="off"
								autocapitalize="characters"
								spellcheck="false"
								placeholder={SETUP_CODE_FORMAT}
								required
								bind:value={setupCode}
								bind:element={setupCodeInput}
							/>
						{/snippet}
					</Field>
					<Field label={t('auth.username')} id="setup-username">
						{#snippet children(f)}
							<Input
								{...f}
								name="username"
								autocomplete="username"
								autocapitalize="none"
								spellcheck="false"
								required
								bind:value={setupUsername}
							/>
						{/snippet}
					</Field>
					<PasswordField
						label={t('auth.password')}
						hint={t('users.password_hint')}
						bind:value={setupPassword}
					/>
					<Field label={t('setup.confirm_password')} id="setup-confirm-password">
						{#snippet children(f)}
							<Input
								{...f}
								type="password"
								name="confirm_password"
								autocomplete="new-password"
								required
								bind:value={setupConfirm}
							/>
						{/snippet}
					</Field>
					<Button type="submit" variant="primary" block {busy}>{t('setup.save')}</Button>
				</form>
			{:else if step === 'password'}
				{#if !passwordOn}
					<Notice class="login-notice" message={t('auth.saml_password_signin_off')} />
				{/if}
				<form class="login-form" novalidate onsubmit={submitPassword} hidden={!passwordOn}>
					<Field label={t('auth.username')} id="username">
						{#snippet children(f)}
							<Input
								{...f}
								invalid={missing === 'username'}
								name="username"
								autocomplete="username"
								autocapitalize="none"
								spellcheck="false"
								required
								bind:value={username}
								bind:element={usernameInput}
							/>
						{/snippet}
					</Field>
					<Field label={t('auth.password')} id="password">
						{#snippet children(f)}
							<div class="password-wrapper">
								<Input
									{...f}
									invalid={missing === 'password'}
									type={shown ? 'text' : 'password'}
									name="password"
									autocomplete="current-password"
									required
									bind:value={password}
									bind:element={passwordInput}
								/>
								<Button
									class="password-toggle"
									size="sm"
									variant="ghost"
									aria-label={shown ? tf('auth.hide_password', 'Hide password') : t('auth.show_password')}
									aria-controls="password"
									onclick={() => (shown = !shown)}
									>{shown ? t('actions.hide_value') : t('actions.show_value')}</Button
								>
							</div>
						{/snippet}
					</Field>
					{#if !compact && !page.remember_me_off}
						<Checkbox
							inline
							class="remember-me"
							label={t('auth.remember_me')}
							name="remember"
							bind:checked={remember}
						/>
					{/if}
					<Button type="submit" variant="primary" block {busy}>{t('auth.login')}</Button>
				</form>
				{#if resetAvailable && passwordOn}
					<p class="login-forgot"><a href={link('/set-password')}>{t('auth.forgot_password')}</a></p>
				{/if}
				{#if canPasskey}
					<div class="login-sso">
						{#if passwordOn}<p class="login-divider"><span>{t('auth.or')}</span></p>{/if}
						<Button block icon="password" onclick={() => void usePasskey(false)}
							>{t('auth.passkey_sign_in')}</Button
						>
					</div>
				{/if}

				{#if saml?.enabled}
					<div class="login-sso">
						{#if passwordOn || canPasskey}<p class="login-divider"><span>{t('auth.or')}</span></p>{/if}
						<Button href={samlStartUrl(query.returnPath)} block
							>{@render ssoIcon(saml.button_icon)}{saml.display_name
								? t('auth.login_sso_with', { provider: saml.display_name })
								: t('auth.login_sso')}</Button
						>
					</div>
				{/if}

				{#if !compact && oidc?.enabled}
					<div class="login-sso">
						<p class="login-divider"><span>{t('auth.or')}</span></p>
						<Button href={ssoHref} block>{@render ssoIcon(oidc.button_icon)}{ssoLabel}</Button>
					</div>
				{/if}
			{:else if step === 'change'}
				<form class="login-form" novalidate onsubmit={submitChange}>
					<div class="totp-header">
						<h2 class="totp-title">{t('auth.change_required_title')}</h2>
						<p class="totp-subtitle">{t('auth.change_required')}</p>
					</div>
					<!-- The username for password managers, which file the new password under it -->
					<input
						class="sr-only"
						type="text"
						autocomplete="username"
						value={username.trim()}
						readonly
						tabindex="-1"
						aria-hidden="true"
					/>
					<PasswordField
						label={t('users.new_password')}
						hint={t('users.password_hint')}
						error={changeError.password}
						autofocus
						bind:value={newPassword}
					/>
					<Field label={t('password_link.repeat_password')} id="new-password-again" error={changeError.again}>
						{#snippet children(f)}
							<Input {...f} type="password" autocomplete="new-password" bind:value={newAgain} />
						{/snippet}
					</Field>
					<Button type="submit" variant="primary" block {busy}>{t('auth.change_required_save')}</Button>
					<p class="totp-links">
						<Button variant="link" onclick={() => void backToPassword()}
							>{t('auth.totp_back_to_login')}</Button
						>
					</p>
				</form>
			{:else if step === 'setup'}
				<form class="login-form" novalidate onsubmit={submitSetup}>
					<div class="totp-header">
						<h2 class="totp-title">{t('auth.totp_setup_required_title')}</h2>
						<p class="totp-subtitle" id="{uid}-setup-sub">
							{t('auth.totp_setup_required')}
							{tf('auth.totp_sixth_digit', 'Signs in as soon as you type the sixth digit.')}
						</p>
					</div>
					{#if qrSrc}<img
							src={qrSrc}
							alt={t('settings.signin.totp_qr_alt')}
							class="totp-qr"
							width="200"
							height="200"
						/>{/if}
					{#if setup?.secret}
						<p class="totp-secret">
							<span class="totp-secret-label">{t('settings.totp_manual_key')}</span>
							<code class="mono">{setup.secret}</code>
						</p>
					{/if}
					<Field label={t('auth.totp_code')} id="totp-setup-code">
						{#snippet children(f)}
							<Input
								{...f}
								describedby={[f.describedby, `${uid}-setup-sub`].filter(Boolean).join(' ')}
								invalid={missing === 'code'}
								class="totp-input"
								inputmode="numeric"
								autocomplete="one-time-code"
								bind:value={code}
								bind:element={codeInput}
								oninput={oncodeinput}
							/>
						{/snippet}
					</Field>
					<Button type="submit" variant="primary" block {busy}>{t('auth.totp_verify')}</Button>
					<p class="totp-links">
						<Button variant="link" onclick={() => void backToPassword()}
							>{t('auth.totp_back_to_login')}</Button
						>
					</p>
				</form>
			{:else if step === 'passkey-setup'}
				<form class="login-form" novalidate onsubmit={submitPasskeySetup}>
					<div class="totp-header">
						<h2 class="totp-title">{t('auth.passkey_setup_title')}</h2>
						<p class="totp-subtitle">{t('auth.passkey_setup_required')}</p>
					</div>
					{#if canPasskey}
						<Field label={t('account.passkey_name')} id="passkey-name" hint={t('account.passkey_name_hint')}>
							{#snippet children(f)}
								<Input {...f} maxlength={64} autocomplete="off" bind:value={passkeyName} />
							{/snippet}
						</Field>
						<Button type="submit" variant="primary" block icon="password" {busy}
							>{t('account.passkey_add')}</Button
						>
					{:else}
						<Notice tone="warning" message={t('auth.passkey_unavailable')} />
					{/if}
					<p class="totp-links">
						<Button variant="link" onclick={() => void backToPassword()}
							>{t('auth.totp_back_to_login')}</Button
						>
					</p>
				</form>
			{:else if step === 'codes'}
				<div class="login-form">
					<Notice tone="warning" message={t('settings.totp_recovery_warning')} />
					<ul class="recovery-codes mono" aria-label={t('settings.signin.recovery_codes')}>
						{#each recoveryCodes as c (c)}<li>{c}</li>{/each}
					</ul>
					<Button variant="primary" block onclick={() => done(afterCodes)}
						>{t('settings.signin.recovery_saved')}</Button
					>
				</div>
			{:else}
				<form class="login-form" novalidate onsubmit={submitTotp}>
					<div class="totp-header">
						<h2 class="totp-title">{t('auth.totp_title')}</h2>
						<p class="totp-subtitle" id="{uid}-totp-sub">
							{#if totpOffered}
								{t('auth.totp_subtitle')}
								{tf('auth.totp_sixth_digit', 'Signs in as soon as you type the sixth digit.')}
							{:else}
								{t('auth.passkey_second_subtitle')}
							{/if}
						</p>
					</div>
					{#if passkeyOffered && !useRecovery}
						<Button
							variant={totpOffered ? 'secondary' : 'primary'}
							block
							icon="password"
							{busy}
							onclick={() => void usePasskey(true)}>{t('auth.passkey_use')}</Button
						>
						{#if totpOffered}<p class="login-divider"><span>{t('auth.or')}</span></p>{/if}
					{:else if methods.includes('passkey') && !canPasskey && !useRecovery}
						<Notice tone="warning" message={t('auth.passkey_unavailable')} />
					{/if}
					{#if useRecovery}
						<Field label={t('auth.totp_recovery_code')} id="recovery-code">
							{#snippet children(f)}
								<Input
									{...f}
									invalid={missing === 'code'}
									class="mono"
									placeholder={RECOVERY_FORMAT}
									autocomplete="off"
									spellcheck="false"
									maxlength={9}
									bind:value={recovery}
									bind:element={recoveryInput}
								/>
							{/snippet}
						</Field>
					{:else if totpOffered}
						<Field label={t('auth.totp_code')} id="totp-code">
							{#snippet children(f)}
								<Input
									{...f}
									describedby={[f.describedby, `${uid}-totp-sub`].filter(Boolean).join(' ')}
									invalid={missing === 'code'}
									class="totp-input"
									inputmode="numeric"
									autocomplete="one-time-code"
									bind:value={code}
									bind:element={codeInput}
									oninput={oncodeinput}
								/>
							{/snippet}
						</Field>
					{/if}
					{#if useRecovery || totpOffered}
						<Button type="submit" variant="primary" block {busy}>{t('auth.totp_verify')}</Button>
					{/if}
					<p class="totp-links">
						{#if recoveryOffered || useRecovery}
							<Button variant="link" onclick={() => void toggleRecovery()}
								>{useRecovery
									? totpOffered
										? t('auth.totp_use_code')
										: t('auth.passkey_use')
									: t('auth.totp_use_recovery')}</Button
							>
						{/if}
						<Button variant="link" onclick={() => void backToPassword()}
							>{t('auth.totp_back_to_login')}</Button
						>
					</p>
				</form>
			{/if}

			{#if page.attestation}
				<AttestBadge badge={page.attestation} appName={page.app_name} />
			{/if}
		</div>

		<!-- At the bottom of the page, on the form's left edge -->
		<footer class="login-footer">
			<div class="login-footer-row">
				<!-- The top bar's language menu, opening above when there is no room below -->
				<div class="login-footer-tools">
					<LanguageMenu trigger="label" align="start" onchoose={changeLanguage} />
					<!-- The accessibility panel, before sign-in too -->
					<Button
						variant="ghost"
						size="sm"
						icon="accessibility_new"
						aria-haspopup="dialog"
						onclick={() => (a11y.open = true)}>{t('accessibility.title')}</Button
					>
				</div>
				{#if page.branding.show_powered_by && !poweredByShown()}
					<p class="login-version">
						{t('branding.powered_by')} <span translate="no">NeoDesk</span>
						{page.app_version}
					</p>
				{:else if compact}
					<p class="login-version">{page.app_name} {page.app_version}</p>
				{/if}
			</div>
			{#if languageError}<p class="login-language-error" role="alert">{languageError}</p>{/if}
			{#if !compact && page.branding.footer_text}
				<p class="login-footer-custom">{page.branding.footer_text}</p>
			{/if}
		</footer>
	</main>
</div>

<style>
	.login-root {
		display: flex;
		min-height: calc(100vh - var(--powered-by-h, 0px));
		min-height: calc(100dvh - var(--powered-by-h, 0px));
	}
	/* With the picture panel beside the form (PromoPanel shows from 900 px),
	   the picture runs to the bottom of the window, and the "Powered by
	   NeoDesk" badge the layout draws after this page sits under the form's
	   column, not across both */
	@media (min-width: 900px) {
		.login-root > :global(.login-promo) {
			margin-bottom: calc(-1 * var(--powered-by-h, 0px));
		}
		.login-root:has(> :global(.login-promo)) + :global(.powered-by-badge) {
			margin-inline-start: 50%;
		}
	}
	/* One column: the form in the middle of the page (a little above it), the
	   language and version at the bottom, both on the same left edge */
	.login-main {
		display: flex;
		flex: 1;
		flex-direction: column;
		align-items: center;
		padding: var(--space-6) var(--space-4) var(--space-5);
	}
	.login-box,
	.login-footer {
		width: 100%;
		max-width: 360px;
	}
	.login-box {
		margin-block: auto;
		padding-block: var(--space-6) 8vh;
	}
	.login-box > :global(.login-brand) {
		margin-bottom: calc(var(--space-6) + var(--space-2));
	}
	.login-box > :global(.login-brand .brand-logo-full) {
		height: 32px;
	}
	.login-title {
		margin-bottom: var(--space-5);
		font-size: var(--text-xl);
		line-height: 1.2;
	}
	.login-title:has(+ .login-subtitle) {
		margin-bottom: var(--space-1);
	}
	.login-subtitle {
		margin-bottom: var(--space-5);
		color: var(--text-muted);
		overflow-wrap: anywhere;
	}
	.login-box > :global(.login-notice) {
		margin-bottom: var(--space-4);
	}
	.login-leaving {
		color: var(--text-muted);
	}
	.login-forgot {
		margin: var(--space-3) 0 0;
		text-align: center;
		font-size: var(--text-sm);
	}
	.login-form {
		display: flex;
		flex-direction: column;
		gap: var(--space-4);
	}
	.login-form > :global(.form-group) {
		margin: 0;
	}
	/* The Show button sits inside the field's end, as high as the field */
	.password-wrapper {
		position: relative;
		display: flex;
	}
	.password-wrapper > :global(.form-input) {
		padding-inline-end: calc(var(--space-2) + 7ch);
	}
	/* As high as the field, so it is a full touch target (44 px on touch screens) */
	.password-wrapper > :global(.password-toggle) {
		position: absolute;
		top: 0;
		bottom: 0;
		inset-inline-end: 0;
		min-height: 0;
		height: auto;
	}
	/* A logo, so larger than the glyph icons of the other buttons; at the start of the label (the right in RTL) */
	.sso-icon {
		flex: none;
		width: 24px;
		height: 24px;
		object-fit: contain;
	}
	.login-divider {
		display: flex;
		align-items: center;
		gap: var(--space-3);
		margin: var(--space-4) 0;
		color: var(--text-muted);
	}
	.login-divider::before,
	.login-divider::after {
		content: '';
		flex: 1;
		border-top: 1px solid var(--rule);
	}
	.totp-title {
		margin-bottom: var(--space-1);
		font-size: var(--text-md);
	}
	.totp-subtitle {
		color: var(--text-muted);
	}
	.login-form :global(.totp-input) {
		font-size: var(--text-md);
		letter-spacing: 0.2em;
	}
	.totp-qr {
		align-self: center;
		background: #fff;
		border-radius: var(--radius);
	}
	.totp-secret {
		display: flex;
		flex-direction: column;
		gap: var(--space-1);
		overflow-wrap: anywhere;
	}
	.totp-secret-label {
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.recovery-codes {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: var(--space-1) var(--space-4);
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.totp-links {
		display: flex;
		flex-wrap: wrap;
		justify-content: space-between;
		gap: var(--space-2);
	}
	/* Text links that are buttons: a 44 px target on touch screens */
	@media (pointer: coarse) {
		.totp-links > :global(.btn) {
			min-height: 44px;
		}
	}
	.login-footer {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.login-footer-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-2) var(--space-4);
	}
	.login-footer-tools {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
	}
	.login-footer p {
		margin: 0;
	}
	.login-language-error {
		color: var(--danger);
	}
	/* Phones: the form starts near the top, where the keyboard leaves it in view */
	@media (max-width: 640px) {
		.login-box {
			margin-top: 0;
			padding-block: var(--space-4) var(--space-6);
		}
	}
</style>
