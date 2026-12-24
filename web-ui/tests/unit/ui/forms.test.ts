import { describe, expect, test } from 'vitest';
import { ApiError } from '../../../src/lib/api/client.ts';
import { createForm } from '#lib/ui/form.svelte.ts';

describe('form helper', () => {
	const initial = { name: 'a', port: 1, tags: ['x'] };

	test('an ApiError with a field in its body lands on that field, others go to the status line', async () => {
		let err: unknown = new ApiError('Use a port from 1 to 65535.', 400, { data: { field: 'port' } });
		const form = createForm({
			initial,
			submit: () => {
				throw err;
			}
		});
		await form.submit();
		expect(form.errors.port).toBe('Use a port from 1 to 65535.');
		err = new ApiError('The server is offline.', 0);
		await form.submit();
		expect(form.status).toEqual({ state: 'error', message: 'The server is offline.' });
		expect(form.errors.port).toBeUndefined();
		err = new TypeError('x is undefined');
		await form.submit();
		expect(form.status.message).toBe('Could not save. Your changes are still here.');
	});
});
