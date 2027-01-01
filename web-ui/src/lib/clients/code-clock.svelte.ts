import { formatNumber } from '#lib/i18n/format.ts';
import { t } from '#lib/i18n/i18n.svelte.ts';
import { remaining } from './pairing.ts';

/**
 * How long a new pairing code still works, looked at every 5 seconds while
 * the code is shown and still works. Made while a component starts.
 *
 *   const clock = new CodeClock(() => code);   // code: { endsAt } or null
 *   clock.text                                 // "10 more minutes"
 */
export class CodeClock {
	now = $state(Date.now());
	#left = $derived.by(() => {
		const code = this.#code();
		return code ? remaining(Math.round((code.endsAt - this.now) / 1000)) : null;
	});
	readonly #code: () => { endsAt: number } | null;

	constructor(code: () => { endsAt: number } | null) {
		this.#code = code;
		$effect(() => {
			const shown = code();
			if (!shown) return;
			this.now = Date.now();
			const timer = setInterval(() => {
				this.now = Date.now();
				if (this.now >= shown.endsAt) clearInterval(timer);
			}, 5000);
			return () => clearInterval(timer);
		});
	}

	get expired(): boolean {
		return this.#left?.kind === 'expired';
	}

	get text(): string {
		const left = this.#left;
		if (!left) return '';
		if (left.kind === 'expired') return t('pairing.expired_hint');
		if (left.kind === 'under_minute') return t('pairing.valid_under_minute');
		return t('pairing.valid_minutes', { count: formatNumber(left.count) });
	}
}
