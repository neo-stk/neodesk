import type { HandleClientError } from '@sveltejs/kit/hooks';
import { LEAVING, NOT_FETCHED, notFetched } from '#lib/public/page-retry.ts';

/**
 * The demo build (ND_DEMO=1) answers the server's requests in the browser:
 * its server starts before the app does (lib/demo/install.ts). In every
 * other build __ND_DEMO__ is false and the import is left out.
 */

export const init = async (): Promise<void> => {
	if (__ND_DEMO__) await (await import('#lib/demo/install.ts')).installDemo();
};

/**
 * Whether the browser has started to leave the page: from beforeunload
 * until the page shows again. A beforeunload listener that keeps the page
 * (SvelteKit's, when a beforeNavigate callback cancels) calls it off.
 */
let leaving = false;
addEventListener('beforeunload', (e) => {
	leaving = true;
	setTimeout(() => {
		if (e.defaultPrevented) leaving = false;
	});
});
addEventListener('pageshow', () => {
	leaving = false;
});

/**
 * Logs what went wrong with the page's address, except the
 * code that did not arrive because the browser is leaving the page:
 * Firefox cancels the downloads of a page it leaves, and the page still
 * hears of the failed imports before it goes. Nothing is wrong then.
 * The server never hears of any of this. The message tells the error page
 * (routes/+error.svelte) which of the two it is.
 */
export const handleError: HandleClientError = ({ kind, error, event }) => {
	if (kind !== 'unknown') return;
	const fetched = !notFetched(error);
	if (leaving && !fetched) return { message: LEAVING };
	console.error(`${event.url.pathname}:`, error);
	if (!fetched) return { message: NOT_FETCHED };
};
