/** Follow a link() from code (a row click) */
import { goto } from '$app/navigation';

export function go(href: string): void {
	// href comes from link(), which already adds the base
	// eslint-disable-next-line svelte/no-navigation-without-resolve
	void goto(href);
}
