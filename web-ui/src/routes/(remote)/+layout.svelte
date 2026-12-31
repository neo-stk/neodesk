<!--
  The remote client's pages (/remote, /remote/<id>, /remote/login,
  /remote/guest): no console shell. Loads the strings and the theme, then
  the page; each page asks for its own data (a guest link has no session).
  Remembered device passwords are forgotten when this browser signs out
  (DECISIONS S5).

  Every page of this group ends with the "Powered by NeoDesk" badge when
  the server says so (PoweredBy), but the viewer of a running session
  (NO_BADGE_ROUTES in lib/public/powered-by.ts).
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import { onMount } from 'svelte';
	import { tf } from '#lib/i18n/i18n.svelte.ts';
	import PoweredBy from '#lib/public/PoweredBy.svelte';
	import { startRemotePage } from '#lib/remote/boot.ts';
	import { watchSignOut } from '#lib/remote/secure-store.ts';
	import StartError from '#lib/shell/StartError.svelte';
	import DialogHost from '#lib/ui/DialogHost.svelte';
	import ToastHost from '#lib/ui/ToastHost.svelte';

	let { children }: { children: Snippet } = $props();

	let ready = $state(false);
	let failed = $state(false);
	let busy = $state(false);

	async function start() {
		busy = true;
		failed = false;
		try {
			await startRemotePage();
			ready = true;
		} catch {
			failed = true;
		} finally {
			busy = false;
		}
	}

	onMount(() => {
		void start();
		return watchSignOut();
	});
</script>

{#if ready}
	{@render children()}
	<PoweredBy />
{:else if failed}
	<StartError
		message={tf('shell.start_failed', 'The console could not start.')}
		{busy}
		onretry={() => void start()}
	/>
{/if}

<DialogHost />
<ToastHost />
