// @vitest-environment node
import * as v from 'valibot';
import { expect, test } from 'vitest';
import { ServerKeyCheck } from '../../../src/lib/api/settings.ts';

// The server answers counting_since as an API time, null while nothing is counted
test('the server key check reads counting_since as a time or null', () => {
	const counting = v.parse(ServerKeyCheck, {
		enforced: false,
		devices_without_key: 3,
		counting_since: '2026-11-22T10:00:00.000Z'
	});
	expect(counting.counting_since).toBe('2026-11-22T10:00:00.000Z');
	const none = v.parse(ServerKeyCheck, { enforced: true, devices_without_key: 0, counting_since: null });
	expect(none.counting_since).toBe('');
});
