/**
 * A page of the app whose files the browser couldn't fetch: the connection
 * was gone for a moment. The server knows nothing of it. The page loads
 * again by itself once the server answers; if that fails too, the error
 * page says that the server can't be reached.
 */

/** page.error.message of such a page */
export const NOT_FETCHED = 'page_not_fetched';
/** The same while the browser is on its way to another page */
export const LEAVING = 'page_left';

/** The messages of a page's code that did not arrive, in Firefox, Chromium, Safari and Vite's CSS preload */
const MESSAGES = /dynamically imported module|Importing a module script failed|Unable to preload CSS/;

export function notFetched(error: unknown): boolean {
	return error instanceof Error && MESSAGES.test(error.message);
}

const KEY = 'nd-page-retry';
/** A second failure of the same address within this time is shown */
const AGAIN_MS = 30_000;

/** Whether the address may load again by itself, and notes that it does. */
export function mayRetry(
	href: string,
	now: number,
	storage: Pick<Storage, 'getItem' | 'setItem'> = sessionStorage
): boolean {
	try {
		const [at = '', ...tried] = (storage.getItem(KEY) ?? '').split(' ');
		if (tried.join(' ') === href && now - Number(at) < AGAIN_MS) return false;
		storage.setItem(KEY, `${now} ${href}`);
		return true;
	} catch {
		// Without storage nothing would stop the reloads
		return false;
	}
}
