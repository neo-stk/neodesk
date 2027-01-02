<!--
  "Quick support" (top bar, Help requests; device.connect): it opens on
  the two ways to help someone. Connect by ID opens the device's session
  inside the console, as Remote sessions does (on a phone, the RustDesk
  app; the dialog has no room for the desktop app buttons beside Connect).
  Make a new link makes a session link (one hour, one use) and shows it
  (CodeResult); then the dialog asks
  for the session's state every 2 s while it is open: waiting for the link,
  the app is open and asks the person, then Connect (browser viewer) and
  Open in the desktop app (NeoDesk, or stock RustDesk). The browser viewer
  asks the server for the session password itself when the device wants
  it; the desktop app gets it in its link, fetched once and kept while the
  dialog is open, so the other app can still get it. Declined, ended or expired: say so and offer a new link.
  Closing the dialog keeps the session; Help requests lists it.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { unblockDevice } from '#lib/api/devices.ts';
	import { describeFailure, isReason } from '#lib/remote/failures.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import {
		createSession,
		endSession,
		getOnboardStatus,
		getSession,
		mailSession,
		takeSessionPassword,
		type NewSession,
		type OnboardStatus,
		type SupportSession
	} from '#lib/api/onboard.ts';
	import { formatTime } from '#lib/i18n/format.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { isPhone } from '#lib/remote/capabilities.ts';
	import { sessionPath } from '#lib/remote/console-sessions.svelte.ts';
	import QuickConnect from '#lib/remote/QuickConnect.svelte';
	import { poll } from '#lib/state/live.ts';
	import Button from '#lib/ui/Button.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import MenuButton from '#lib/ui/MenuButton.svelte';
	import MenuItem from '#lib/ui/MenuItem.svelte';
	import States from '#lib/ui/States.svelte';
	import Status from '#lib/ui/Status.svelte';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { APP_NAMES, appLink, appSessionLink, DESKTOP_APPS, type DesktopApp } from '#lib/util/app-links.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import CodeResult from './CodeResult.svelte';
	import { errorText } from './errors.ts';
	import { canConnect, go, isOver, POLL_MS, stateKey, stateTone, viewerPath } from './quick-support.ts';

	interface Props {
		onclose: () => void;
		/** Opens the dialog on a session made before (from the list of open sessions) */
		session?: SupportSession | null;
	}

	let { onclose, session: given = null }: Props = $props();

	let open = $state(true);
	let creating = $state(false);
	let error = $state('');
	let made = $state<NewSession | null>(null);
	// svelte-ignore state_referenced_locally
	let current = $state<SupportSession | null>(given);
	let status = $state<OnboardStatus | null>(null);
	let ending = $state(false);
	let connecting = $state(false);

	async function create() {
		if (creating) return;
		creating = true;
		error = '';
		try {
			made = await createSession({});
			current = made.session;
		} catch (err) {
			error = errorText(err, 'onboard.support.create_failed');
		} finally {
			creating = false;
		}
	}

	onMount(() => {
		void getOnboardStatus()
			.then((s) => (status = s))
			.catch(() => {});
	});

	const phone = typeof window !== 'undefined' && isPhone();

	function connectId(id: string) {
		close();
		go.page(sessionPath(id));
	}

	function openIdInApp(id: string, app: DesktopApp) {
		go.here(appLink(id, app));
	}

	// While the session is open, follow its state
	const following = $derived(!!current && !isOver(current.status));
	$effect(() => {
		if (!following) return;
		const id = current?.id ?? '';
		return poll(
			async () => {
				current = await getSession(id);
			},
			// The dialog follows the session it opened: this keeps going while live updates are paused
			{ every: POLL_MS, immediate: false, essential: true }
		);
	});

	async function mail(to: string) {
		if (!made) return;
		await mailSession(made.session.id, made.code, to);
	}

	function connectBrowser() {
		if (!current) return;
		go.tab(viewerPath(current.device_id));
	}

	/** The session password once fetched, by session: the server hands it over only once */
	let taken: { id: string; password: string } | null = null;

	async function connectApp(app: DesktopApp) {
		if (!current || connecting) return;
		const { id, device_id } = current;
		let password = taken?.id === id ? taken.password : '';
		if (taken?.id !== id) {
			connecting = true;
			try {
				password = await takeSessionPassword(id);
				taken = { id, password };
			} catch {
				// Without it the app asks for the password on the person's screen
			} finally {
				connecting = false;
			}
		}
		go.here(appSessionLink(device_id, password, app));
	}

	async function end() {
		if (!current || ending) return;
		ending = true;
		try {
			current = await endSession(current.id);
		} catch (err) {
			toast.error(errorText(err, 'onboard.support.end_failed'));
		} finally {
			ending = false;
		}
	}

	function again() {
		made = null;
		current = null;
		unblocked = false;
		void create();
	}

	function close() {
		open = false;
		onclose();
	}

	const computer = $derived(current?.hostname || current?.device_id || '');
	const line = $derived(
		current
			? t(stateKey(current), {
					time: formatTime(current.expires_at),
					computer,
					name: computer
				})
			: ''
	);
	// The server refused the person's computer (a revoked or blocked ID, L550): what
	// happened, why and what to do, as the viewer says it, and Unblock right here
	let unblocked = $state(false);
	let unblocking = $state(false);
	const mayUnblock = $derived(can('device.delete'));
	const refused = $derived(
		current?.ended_by === 'refused' && isReason(current.end_reason)
			? describeFailure(current.end_reason, { name: computer, canUnblock: mayUnblock })
			: null
	);
	// The computer asked for an ID another device had: it waits for an
	// administrator, who approves it or releases the ID under Waiting to join.
	const needsAdmin = $derived(current?.ended_by === 'refused' && current.end_reason === 'needs_admin');

	async function unblock() {
		if (!current || unblocking) return;
		unblocking = true;
		try {
			await unblockDevice(current.device_id);
			unblocked = true;
			toast.success(t('onboard.support.unblocked', { name: computer }));
		} catch {
			toast.error(t('onboard.support.unblock_failed', { name: computer }));
		} finally {
			unblocking = false;
		}
	}
</script>

<Dialog bind:open title={t('onboard.support.title')} {onclose}>
	<div class="quick-support">
		{#if !current}
			{#if creating}
				<States kind="loading" message={t('onboard.support.creating')} />
			{:else}
				<section aria-label={tf('remote_dashboard.quick_connect_title', 'Connect by ID')}>
					<QuickConnect
						{phone}
						hint={tf(
							'remote_dashboard.quick_connect_hint',
							'The ID shown in the RustDesk app on the device.'
						)}
						onconnect={connectId}
						onapp={phone ? openIdInApp : null}
					/>
				</section>
				<p class="or"><span>{tf('auth.or', 'or')}</span></p>
				<div>
					<Button flush icon={ICONS.link} class="make-link" onclick={() => void create()}
						>{t('onboard.support.again')}</Button
					>
				</div>
			{/if}
			<FormStatus message={error} tone={error ? 'error' : 'neutral'} />
		{:else}
			{#if made && current.status === 'waiting'}
				<p class="hint">{t('onboard.support.text')}</p>
				<CodeResult
					link={made.link}
					linkLabel={t('onboard.result.session_link')}
					displayCode={made.display_code}
					showCode={false}
					https={status?.console.https ?? made.link.startsWith('https:')}
					mail={status?.mail ?? false}
					onmail={mail}
				/>
			{/if}
			<div class="state" role="status">
				<div class="state-line">
					<Status tone={stateTone(current.status)} label={line} />
					{#if !isOver(current.status)}
						<!-- Ends what the line above names, so it sits next to it -->
						<Button
							variant="danger-quiet"
							size="sm"
							class="end-session"
							busy={ending}
							onclick={() => void end()}
							>{current.status === 'waiting'
								? t('onboard.support.cancel_link')
								: t('onboard.support.end')}</Button
						>
					{/if}
				</div>
				{#if refused}
					<p class="refused-what">{refused.what}</p>
					<p class="hint">{refused.why}</p>
					<p class="hint">{unblocked ? t('onboard.support.unblocked', { name: computer }) : refused.todo}</p>
					{#if refused.actions.includes('unblock') && !unblocked}
						<div>
							<Button flush icon="lock_open" busy={unblocking} onclick={() => void unblock()}
								>{t('onboard.support.unblock')}</Button
							>
						</div>
					{/if}
				{/if}
				{#if needsAdmin}
					<p class="refused-what">{t('registrations.former_join_waiting')}</p>
				{/if}
				{#if current.status === 'allowed' && current.password_ready}
					<p class="hint">{t('onboard.support.state_allowed_hint')}</p>
				{/if}
				{#if computer && !isOver(current.status)}
					<dl class="facts">
						<dt>{t('onboard.support.computer')}</dt>
						<dd>{[current.hostname, current.device_id].filter(Boolean).join(', ')}</dd>
						{#if current.platform}
							<dt>{t('onboard.support.system')}</dt>
							<dd>{current.platform}</dd>
						{/if}
					</dl>
				{/if}
			</div>
			{#if current.status === 'waiting' || current.status === 'opened' || current.status === 'asking'}
				<p class="hint">{t('onboard.support.close_hint')}</p>
			{/if}
		{/if}
	</div>
	{#snippet footer()}
		{#if current && canConnect(current)}
			<MenuButton
				icon={ICONS.connect_app}
				class="connect-app"
				disabled={connecting}
				label={t('onboard.support.connect_app')}
			>
				{#each DESKTOP_APPS as app (app)}
					<MenuItem onselect={() => void connectApp(app)}>{APP_NAMES[app]}</MenuItem>
				{/each}
			</MenuButton>
			<Button variant="primary" icon={ICONS.connect} class="connect-browser" onclick={connectBrowser}
				>{t('onboard.support.connect_browser')}</Button
			>
		{:else if current && isOver(current.status)}
			<Button onclick={close}>{t('actions.close')}</Button>
			<Button variant="primary" onclick={again}>{t('onboard.support.again')}</Button>
		{:else}
			<Button onclick={close}>{t('actions.close')}</Button>
		{/if}
	{/snippet}
</Dialog>

<style>
	.quick-support {
		display: flex;
		flex-direction: column;
		gap: var(--space-4);
	}
	/* In a dialog the ID field fills its row (on a phone the app button goes below it) */
	.quick-support :global(.quick-input) {
		max-width: none;
	}
	/* "or" between the two ways, on a rule */
	.or {
		display: flex;
		align-items: center;
		gap: var(--space-3);
		margin: 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.or::before,
	.or::after {
		flex: 1;
		border-top: 1px solid var(--rule);
		content: '';
	}
	.hint {
		margin: 0;
		color: var(--text-muted);
	}
	.state {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
	}
	.state-line {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-2) var(--space-3);
	}
	.refused-what {
		margin: 0;
		font-weight: 600;
	}
	.facts {
		display: grid;
		grid-template-columns: max-content 1fr;
		gap: var(--space-1) var(--space-4);
		margin: 0;
	}
	.facts dt {
		color: var(--text-muted);
	}
	.facts dd {
		margin: 0;
	}
</style>
