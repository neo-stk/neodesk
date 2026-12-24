<!--
  Pages behind sign-in. Starts the console (session, strings, theme, my
  status), then draws the shell around the page. While it starts, an empty
  frame in the shell's shape (no text: the strings are not there yet);
  when it fails, one sentence and Try again. Nobody signed in: the sign-in
  page, with the way back here.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import { ApiError } from '#lib/api/client.ts';
	import { savedLanguage, tf } from '#lib/i18n/i18n.svelte.ts';
	import { loadingConsoleText } from '#lib/i18n/loading.ts';
	import { appPath } from '#lib/nav.ts';
	import { session, sectionDenied, startSession } from '#lib/state/session.svelte.ts';
	import { initPresence } from '#lib/state/presence.svelte.ts';
	import { startTheme } from '#lib/shell/theme-choice.ts';
	import Button from '#lib/ui/Button.svelte';
	import { announce } from '#lib/ui/announce.svelte.ts';
	import NoAccess from '#lib/shell/NoAccess.svelte';
	import Console from '#lib/shell/Console.svelte';
	import IncomingCalls from '#lib/neopbx/IncomingCalls.svelte';
	import { goLogin } from '#lib/shell/session-guard.svelte.ts';

	let { children }: { children: Snippet } = $props();

	let starting = $state(false);

	async function start() {
		starting = true;
		session.error = null;
		try {
			await startSession();
			const boot = session.raw;
			if (boot) startTheme(boot.branding.theme_mode, boot.palettes);
			initPresence();
		} catch (err) {
			if (err instanceof ApiError && err.status === 401) {
				goLogin(err.code);
				return;
			}
			const failed = tf('shell.start_failed', 'The console could not start.');
			session.error =
				err instanceof ApiError && err.status !== 0 && err.status !== 200
					? `${failed} (HTTP ${err.status})`
					: failed;
		} finally {
			starting = false;
		}
	}

	// The start frame is only shapes: screen readers hear that the console
	// loads, in the browser's language before the strings are there (#635)
	const loadingText = $derived(
		tf('shell.loading_console', loadingConsoleText(savedLanguage(), globalThis.navigator?.languages ?? []))
	);
	onMount(() => {
		announce(loadingText);
		void start();
	});

	// The page's panel access section decides can() there and whether it opens
	// at all, as the server's guard does for a page load
	const path = $derived(appPath(page.url.pathname));
	$effect.pre(() => {
		session.path = path;
	});
	const denied = $derived(sectionDenied(path));
</script>

{#if session.ready}
	<Console {denied}
		>{#if denied}<NoAccess />{:else}{@render children()}{/if}</Console
	>
	<IncomingCalls />
{:else if session.error}
	<div class="start-error" role="alert">
		<p>{session.error}</p>
		<Button onclick={() => void start()} busy={starting}>{tf('errors.try_again', 'Try again')}</Button>
	</div>
{:else}
	<div class="start-frame" aria-busy="true">
		<p class="sr-only">{loadingText}</p>
		<div class="frame-rail"></div>
		<div class="frame-nav"></div>
		<div class="frame-main"><div class="frame-topbar"></div></div>
	</div>
{/if}

<style>
	.start-frame {
		display: flex;
		min-height: 100vh;
		min-height: 100dvh;
	}
	.frame-rail {
		flex: none;
		width: var(--rail-w);
		border-inline-end: 1px solid var(--ui-line);
		background: var(--ui-rail);
	}
	.frame-nav {
		flex: none;
		width: var(--nav-w);
		border-inline-end: 1px solid var(--ui-line);
		background: var(--bg);
	}
	.frame-main {
		flex: 1;
	}
	.frame-topbar {
		height: var(--topbar-h);
		border-bottom: 1px solid var(--ui-line);
	}
	@media (max-width: 767px) {
		.frame-rail,
		.frame-nav {
			display: none;
		}
	}
	.start-error {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		gap: var(--space-3);
		max-width: var(--measure);
		padding: var(--space-7) var(--page-pad);
	}
	.start-error p {
		color: var(--danger);
	}
</style>
