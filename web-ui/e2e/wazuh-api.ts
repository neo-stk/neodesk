import type { APIResponse, Page } from '@playwright/test';
import { csrfHeaders, expect } from './fixtures.ts';

/** Sends requests with the page's session */
export async function api(page: Page) {
	const headers = await csrfHeaders(page);
	// A keep-alive connection the console closed after 5 s of quiet: send again (ECONNRESET)
	return (method: string, url: string, data?: object) =>
		page.request.fetch(url, { method, headers, data, maxRetries: 1, timeout: 30_000 });
}

/** The answer's data; the panel's own routes answer without the envelope */
export async function data<T>(response: APIResponse): Promise<T> {
	expect(response.ok(), `${response.status()} ${await response.text()}`).toBe(true);
	const body = (await response.json()) as { data?: T };
	return (body.data ?? body) as T;
}
