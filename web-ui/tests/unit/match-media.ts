import { vi } from 'vitest';

/** The system's answers to media queries; no for a query that isn't listed */
export function stubMatchMedia(answers: Record<string, boolean> = {}) {
	vi.stubGlobal('matchMedia', (query: string) => ({
		matches: answers[query] ?? false,
		media: query,
		addEventListener: () => {},
		removeEventListener: () => {}
	}));
}
