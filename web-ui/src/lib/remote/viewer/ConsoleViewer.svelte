<!--
  The console's remote viewer: the shell keeps it mounted while sessions
  are open, on every page. On the session page (/remote/session/<id>) it
  fills the main area; elsewhere it is hidden and parked, with every
  session still connected (console-sessions.svelte.ts). The address
  follows the tab picked in the viewer; such a change opens nothing. When the shell goes (sign-out,
  another part of the app) the sessions end.
-->
<script lang="ts">
	import { onDestroy, untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { appPath, link } from '#lib/nav.ts';
	import { consoleSessions, sessionPath } from '../console-sessions.svelte.ts';
	import RemoteViewer from './RemoteViewer.svelte';

	const cs = consoleSessions;

	// Only another active tab moves the address. An address that changes by
	// itself (a link, Back, a new connection) is the session page's to follow:
	// it opens or picks the device, and that is the active tab then.
	$effect(() => {
		const id = cs.viewer?.activeId;
		if (id) untrack(() => follow(id));
	});

	function follow(id: string) {
		const want = sessionPath(id);
		if (!cs.shown || appPath(page.url.pathname) === want) return;
		// eslint-disable-next-line svelte/no-navigation-without-resolve -- link() adds the base
		void cs.following(id, goto(link(want), { replaceState: true }));
	}

	onDestroy(() => cs.teardown());

	function openSession(id: string) {
		// eslint-disable-next-line svelte/no-navigation-without-resolve -- link() adds the base
		void goto(link(sessionPath(id)));
	}

	/** Closing the tab or leaving the console ends the sessions: the browser asks first */
	function onbeforeunload(e: BeforeUnloadEvent) {
		if (!cs.count) return;
		e.preventDefault();
		e.returnValue = '';
	}
</script>

<svelte:window {onbeforeunload} />

{#if cs.viewer && cs.data}
	<div class="console-viewer" hidden={!cs.shown}>
		<RemoteViewer
			data={cs.data}
			viewer={cs.viewer}
			embedded
			shown={cs.shown}
			onopen={openSession}
			onopennewtab={(id) => cs.openInNewTab(id)}
			onfullscreen={(on) => (cs.immersive = on)}
		/>
	</div>
{/if}

<style>
	/* The viewer's own layers (its bar, notes and menus) stay inside it,
	   under the console's drawer, its overlay and the top bar's menus */
	.console-viewer {
		isolation: isolate;
		display: flex;
		flex: 1;
		flex-direction: column;
		min-height: 0;
	}
	.console-viewer[hidden] {
		display: none;
	}
</style>
