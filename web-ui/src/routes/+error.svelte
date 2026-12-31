<!--
  Errors inside the app: an address no page has (404) or a page that
  failed to load. The look of the server's error pages (lib/public/ErrorPage).
  A page whose files didn't arrive loads again by itself first
  (lib/public/page-retry.ts).
  It is outside the groups whose layouts draw the "Powered by NeoDesk"
  badge, so it draws it itself.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import { getLoginPage } from '#lib/api/signin.ts';
	import ErrorPage from '#lib/public/ErrorPage.svelte';
	import PoweredBy from '#lib/public/PoweredBy.svelte';
	import { LEAVING, mayRetry, NOT_FETCHED } from '#lib/public/page-retry.ts';

	const reason = $derived(page.error?.message);
	const unreached = $derived(reason === NOT_FETCHED || reason === LEAVING);
	// Only this error's own retry holds the page back, not a later one's
	// svelte-ignore state_referenced_locally
	let retrying = $state(unreached);

	onMount(async () => {
		if (!retrying) return;
		// The next page is coming; if it doesn't, this one loads again
		if (reason === LEAVING) await new Promise((r) => setTimeout(r, 3000));
		if (mayRetry(location.href, Date.now())) {
			try {
				await getLoginPage();
				location.reload();
				return;
			} catch {
				/* the server is still out of reach: say so */
			}
		}
		retrying = false;
	});
</script>

{#if !retrying}
	<ErrorPage
		status={unreached ? 0 : page.status === 403 || page.status === 404 ? page.status : 500}
		details={import.meta.env.DEV ? (page.error?.message ?? '') : ''}
	/>
	<PoweredBy />
{/if}
