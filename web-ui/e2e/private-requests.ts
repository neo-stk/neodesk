import type { APIRequestContext } from '@playwright/test';

/** Playwright's error for a failed request holds its log, with the request's headers */
const PRIVATE = /\b(?:cookie|set-cookie|x-csrf-token|authorization):/i;

const guarded = new WeakSet<object>();

/**
 * Keeps the session cookie and the CSRF token out of the errors of failed
 * API requests (page.request, context.request, the request fixture). Every
 * request method of every context goes through one fetch, so one call covers
 * the whole process; more calls change nothing.
 */
export function keepHeadersPrivate(context: APIRequestContext): void {
	const proto = Object.getPrototypeOf(context) as Pick<APIRequestContext, 'fetch'>;
	if (guarded.has(proto)) return;
	guarded.add(proto);
	const fetch = proto.fetch;
	proto.fetch = async function (this: APIRequestContext, ...args: Parameters<typeof fetch>) {
		try {
			return await fetch.apply(this, args);
		} catch (error) {
			const message = error instanceof Error ? error.message : String(error);
			// eslint-disable-next-line preserve-caught-error -- The original error and stack contain private headers.
			throw new Error(
				message
					.split(/\r?\n/)
					.filter((line) => !PRIVATE.test(line))
					.join('\n')
			);
		}
	} as APIRequestContext['fetch'];
}
