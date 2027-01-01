import { replaceState } from '$app/navigation';
import { page } from '$app/state';

/** url with ?tab=, keeping other parameters; the standard tab is left out */
export function urlForTab(url: URL, tab: string, standard?: string): URL {
	const next = new URL(url);
	if (tab === standard) next.searchParams.delete('tab');
	else next.searchParams.set('tab', tab);
	return next;
}

/** Writes the open tab into the page's own address */
export function keepTab(tab: string, standard?: string): void {
	// eslint-disable-next-line svelte/no-navigation-without-resolve -- this page's own URL with ?tab=
	replaceState(urlForTab(new URL(location.href), tab, standard), page.state);
}
