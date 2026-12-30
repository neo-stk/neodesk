<!--
  The console around every page behind sign-in: the kit's frame
  (#lib/shell/Frame.svelte: rail with Support, Manage and Settings, the
  entry list, top bar with search and the bell, Help, the phone layout)
  with NeoDesk's own parts in its places:

  - banner: the emergency mode bar, Sign in as, or the demo's bar
  - actions: Quick support at the end of the top bar
  - strip: the open remote sessions under the top bar
  - top: the way back to the setup guide, the entry's title with its tabs
    (hidden on detail pages, which keep their own h1), the session viewer
  - help: the way back to the setup guide and Platform support
  - navFoot: the install's footer text and "Powered by NeoDesk"
  - hosts: chat, the device panel, the restart prompt, Quick support and
    Signed-in devices

  A remote session page takes the whole window (the frame's focus); while
  a session fills the screen (immersive) the top bar goes too. Here the
  console also starts the session guard, the bell and the live events.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import {
		announceImpersonationChange,
		extendImpersonation,
		onImpersonationChange,
		stopImpersonation
	} from '#lib/api/impersonation.ts';
	import ChatHost from '#lib/chat/ChatHost.svelte';
	import { chat } from '#lib/chat/client.svelte.ts';
	import DemoBanner from '#lib/demo/DemoBanner.svelte';
	import DevicePanelHost from '#lib/devices/DevicePanelHost.svelte';
	import GuideLink from '#lib/guide/GuideLink.svelte';
	import GuideReturn from '#lib/guide/GuideReturn.svelte';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { appPath, link } from '#lib/nav.ts';
	import { closeQuickSupport, openQuickSupport, quickSupport } from '#lib/onboard/open.svelte.ts';
	import QuickSupportDialog from '#lib/onboard/QuickSupportDialog.svelte';
	import SessionsSheet from '#lib/people/SessionsSheet.svelte';
	import { consoleSessions } from '#lib/remote/console-sessions.svelte.ts';
	import ConsoleViewer from '#lib/remote/viewer/ConsoleViewer.svelte';
	import SessionStrip from '#lib/remote/viewer/SessionStrip.svelte';
	import EntryTabs from '#lib/shell/EntryTabs.svelte';
	import Frame from '#lib/shell/Frame.svelte';
	import ViewingAsBanner from '#lib/shell/ViewingAsBanner.svelte';
	import { embedded, pageInfo } from '#lib/shell/page.svelte.ts';
	import { viewedName, viewingTitle } from '#lib/shell/viewing-as.ts';
	import { can, session } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Icon from '#lib/ui/Icon.svelte';
	import IconButton from '#lib/ui/IconButton.svelte';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import { lazy } from '#lib/util/lazy.ts';
	import { accountSheets } from './account-sheets.svelte.ts';
	import { notificationFeed, searchSources } from './frame-sources.ts';
	import { onPanelEvents, startLiveEvents, stopLiveEvents } from './live-events.svelte.ts';
	import NavFoot from './NavFoot.svelte';
	import {
		documentTitle,
		isDetailPath,
		kitMatch,
		kitNav,
		pageHeadingOf,
		showsEntryHead
	} from './nav-pages.ts';
	import { onPanelEvent, startNotifications, stopNotifications } from './notifications.svelte.ts';
	import RailLogo from './RailLogo.svelte';
	import { dismissEnding, guard, startGuard, staySignedIn, stopGuard } from './session-guard.svelte.ts';

	let { children, denied = false }: { children: Snippet; denied?: boolean } = $props();

	const restartPrompt = lazy(() => import('#lib/settings/RestartPrompt.svelte'));
	const cs = consoleSessions;

	const SESSION_ROUTE = '/(console)/remote/session/[deviceId]';
	const sessionPage = $derived((page.route.id as string | null) === SESSION_ROUTE);
	const path = $derived(appPath(page.url.pathname));
	const detail = $derived(isDetailPath(path));
	const match = $derived(kitMatch(kitNav(session.nav), path, page.url.searchParams));
	const showHead = $derived(showsEntryHead(match, detail) && !denied && !sessionPage && !page.error);

	// The page's own h1, kept current while the page changes it (a tab, a name):
	// it names a detail page or a page outside the menu in the document title
	let pageHeading = $state('');
	onMount(() => {
		const main = document.getElementById('main-content');
		if (!main) return;
		let frame = 0;
		const read = () => {
			frame = 0;
			pageHeading = pageHeadingOf(main);
		};
		read();
		const watch = new MutationObserver(() => {
			if (!frame) frame = requestAnimationFrame(read);
		});
		watch.observe(main, { subtree: true, childList: true, characterData: true });
		return () => {
			watch.disconnect();
			if (frame) cancelAnimationFrame(frame);
		};
	});

	// A page outside the menu that names no title of its own: its h1 names it
	// in the frame too (the phone top bar), as the menu's entry would
	let lent = '';
	$effect(() => {
		const heading = pageHeading;
		if (match.entry || !heading) return;
		if (pageInfo.title === null || pageInfo.title === lent) {
			lent = heading;
			pageInfo.title = heading;
		}
	});

	function title(): string {
		const base = documentTitle(match, detail, pageInfo.title || pageHeading || null, session.appName);
		const user = session.user;
		const shown = session.impersonation
			? viewingTitle(
					t('impersonation.tab_title', {
						username: viewedName({ username: user?.username, display_name: user?.display_name })
					}),
					base
				)
			: base;
		return `${chat.total ? `(${chat.total}) ` : ''}${shown}`;
	}

	/* ── Start: session watch, the bell, live events ── */

	onMount(() => {
		startGuard(session.raw?.session_policy);
		const cleanups: (() => void)[] = [stopGuard, onImpersonationChange(() => location.reload())];
		if (!embedded) {
			startNotifications();
			cleanups.push(stopNotifications);
			if (can('enrollment.approve')) {
				startLiveEvents();
				cleanups.push(stopLiveEvents, onPanelEvents(onPanelEvent), onPanelEvents(announce));
			}
		}
		return () => cleanups.forEach((fn) => fn());
	});

	function announce(payload: Record<string, unknown>) {
		const str = (v: unknown) => (typeof v === 'string' || typeof v === 'number' ? String(v) : '');
		if (payload.type === 'help_request') {
			const status = str(payload.status);
			if (status && status !== 'pending' && status !== 'open') return;
			const name = str(payload.hostname) || str(payload.device_name) || str(payload.device_id);
			toast.info(name || t('notifications.help_request'), name ? t('notifications.help_request') : undefined);
		} else if (payload.type === 'registration_pending') {
			const r = (payload.registration ?? {}) as Record<string, unknown>;
			const name = str(r.hostname) || str(r.device_id) || str(r.id);
			toast.info(
				name || t('notifications.kind_registration'),
				name ? t('notifications.kind_registration') : undefined
			);
		}
	}

	/* ── Sign in as ── */

	function backAsAdmin() {
		announceImpersonationChange();
		location.assign(link('/users'));
	}
</script>

<svelte:head
	>{#if session.raw?.branding.app_description}<meta
			name="description"
			content={session.raw.branding.app_description}
		/>{/if}</svelte:head
>

{#snippet banner()}
	{#if session.emergencyMode}
		<div class="emergency-banner" role="alert">{t('auth.emergency_mode_banner')}</div>
	{/if}
	{#if session.impersonation}
		{@const imp = session.impersonation}
		<ViewingAsBanner
			username={viewedName({ username: session.user?.username, display_name: session.user?.display_name })}
			expiresAt={imp.expires_at}
			serverNow={imp.server_now}
			canExtend={imp.can_extend}
			extendMinutes={15}
			onextend={async () => {
				const s = await extendImpersonation();
				session.impersonation = { ...imp, expires_at: s.expires_at, can_extend: s.can_extend };
			}}
			onstop={async () => {
				try {
					await stopImpersonation();
				} catch {
					/* Over already: loading again shows the admin */
				}
				backAsAdmin();
			}}
			onexpire={backAsAdmin}
		/>
	{:else if __ND_DEMO__}<DemoBanner />{/if}
{/snippet}

{#snippet actions({ compact }: { compact: boolean })}
	{#if can('device.connect')}
		{#if compact}
			<IconButton
				icon={ICONS.help_request}
				label={t('onboard.support.button')}
				aria-haspopup="dialog"
				onclick={() => openQuickSupport()}
			/>
		{:else}
			<Button icon={ICONS.help_request} aria-haspopup="dialog" onclick={() => openQuickSupport()}
				>{t('onboard.support.button')}</Button
			>
		{/if}
	{/if}
{/snippet}

{#snippet strip()}
	{#if !sessionPage}<SessionStrip />{/if}
{/snippet}

{#snippet top()}
	<GuideReturn />
	{#if showHead && match.entry}
		<div class="shell-entry-head">
			<h1 class="shell-entry-title">{match.entry.text}</h1>
			<EntryTabs />
		</div>
	{/if}
	{#if cs.count}<ConsoleViewer />{/if}
{/snippet}

{#snippet help({ close }: { close: () => void })}
	<GuideLink level={3} onopen={close} />
	{#if can('device.view')}
		<p class="help-platforms">
			<a href={link('/cross-platform')} onclick={close}><Icon name="devices" />{t('nav.cross_platform')}</a>
		</p>
	{/if}
{/snippet}

{#snippet navFoot()}
	<NavFoot />
{/snippet}

{#snippet logo({ dark }: { dark: boolean })}
	<RailLogo {dark} />
{/snippet}

{#snippet hosts()}
	{#if can('server.config')}
		{#await restartPrompt.optional() then prompt}<prompt.default />{/await}
	{/if}
	<DevicePanelHost />
	<ChatHost />
	{#if quickSupport.open}
		{#key quickSupport.session}
			<QuickSupportDialog session={quickSupport.session} onclose={closeQuickSupport} />
		{/key}
	{/if}
	{#if accountSheets.sessions}
		<SessionsSheet onclose={() => (accountSheets.sessions = false)} />
	{/if}
{/snippet}

<Frame
	search={searchSources()}
	notifications={notificationFeed}
	idle={{ guard, onstay: staySignedIn, ondismiss: dismissEnding }}
	title={() => title()}
	focus={sessionPage || cs.immersive}
	immersive={cs.immersive}
	{banner}
	{actions}
	{strip}
	{top}
	{help}
	{navFoot}
	{logo}
	{hosts}
>
	{@render children()}
</Frame>

<style>
	.emergency-banner {
		padding: var(--space-2) var(--space-4);
		background: var(--danger);
		color: var(--on-accent);
		font-weight: 600;
	}

	/* Pages size their columns from the width they have, not the window's:
	   the rail and the entry list beside them take their share of it */
	:global(main.main-content) {
		container: page / inline-size;
	}
	/* A table in the main column needs about 720 px: on a narrower page the
	   side column follows the table instead of squeezing it */
	@container page (max-width: 1099px) {
		:global(.page-cols.wide-main) {
			grid-template-columns: minmax(0, 1fr);
		}
	}

	/* The entry's title and tab row above the page */
	.shell-entry-head {
		margin-bottom: 20px;
	}
	.shell-entry-title {
		margin: 0 0 12px;
	}

	/* The page's own h1 gives way to the entry title above it, keeping its
	   actions, description and the Settings search */
	:global(main:has(> .shell-entry-head) .page:not(.no-access) > .page-head > h1) {
		display: none;
	}
	:global(main:has(> .shell-entry-head) .page:not(.no-access) > .page-head:not(:has(> :not(h1)))) {
		display: none;
		margin: 0;
	}
	@media (min-width: 1200px) {
		:global(main:has(> .shell-entry-head) .settings-page > .page-head > .page-description),
		:global(main:has(> .shell-entry-head) .settings-page > .page-head > .settings-search) {
			grid-row: 1;
		}
	}

	.help-platforms {
		margin: 0 0 var(--space-4);
	}
	.help-platforms a {
		display: inline-flex;
		align-items: center;
		gap: var(--space-2);
	}
</style>
