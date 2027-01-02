import { ApiError } from '#lib/api/client.ts';
import { has, t } from '#lib/i18n/i18n.svelte.ts';

/**
 * What a refusal of an invite or a quick support link says: the text of its
 * code (a failed request's, or one named in an answer), or the text of the
 * key `fallback` for a code without one.
 */
export function errorText(err: unknown, fallback: string): string {
	const code = err instanceof ApiError ? err.code : typeof err === 'string' ? err : null;
	const key = `onboard.errors.${code ?? ''}`;
	return t(code && has(key) ? key : fallback);
}
