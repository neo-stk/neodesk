// @vitest-environment node
import { describe, expect, it } from 'vitest';
import { ApiError } from '#lib/api/client.ts';
import { serverWideOnly } from '#lib/rules/responses.ts';

describe('automatic responses of the whole server', () => {
	it("knows the server's refusal to an account that isn't server-wide", () => {
		expect(serverWideOnly(new ApiError('Forbidden', 403, { code: 'server_wide_only' }))).toBe(true);
		// a missing permission or another failure stays a load error
		expect(serverWideOnly(new ApiError('Forbidden', 403))).toBe(false);
		expect(serverWideOnly(new ApiError('Bad', 500, { code: 'server_wide_only' }))).toBe(false);
		expect(serverWideOnly(new Error('server_wide_only'))).toBe(false);
	});
});
