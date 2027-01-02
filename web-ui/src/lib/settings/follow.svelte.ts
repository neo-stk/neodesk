import { tick, untrack } from 'svelte';
import { REVEAL_EVENT } from './reveal-event.ts';
import { findTarget, highlight, whenPresent } from './reveal.ts';
import { decodeHash } from './tabs.ts';

/** The search in the top bar found a setting this address shows already: mark it again */
export function revealAgain(): void {
	$effect(() => {
		const again = (e: Event) => {
			const id = (e as CustomEvent<unknown>).detail;
			const el = typeof id === 'string' ? findTarget(id) : null;
			if (el) highlight(el);
		};
		window.addEventListener(REVEAL_EVENT, again);
		return () => window.removeEventListener(REVEAL_EVENT, again);
	});
}

/** Scrolls to the setting the address names (#<id>) and marks it, also when the search finds it again; null from `hash` follows nothing */
export function followHash(hash: () => string | null): void {
	let following: AbortController | null = null;

	async function follow(to: string): Promise<void> {
		following?.abort();
		following = null;
		if (!to || to === '#') return;
		const ctrl = new AbortController();
		following = ctrl;
		// The forms draw parts of themselves when their data arrives
		const target = await whenPresent(decodeHash(to), ctrl.signal);
		if (!target || ctrl.signal.aborted) return;
		await tick();
		highlight(target);
	}

	$effect(() => {
		const to = hash();
		if (to !== null) untrack(() => void follow(to));
	});
	$effect(() => () => following?.abort());
	revealAgain();
}
