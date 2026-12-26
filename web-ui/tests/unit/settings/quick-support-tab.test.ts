/**
 * Settings › Quick support saves the feedback questions and the offer of the
 * Companion with two requests. When the second fails, the questions count as
 * saved with the ids the server gave them, so the next save keeps them.
 */
import { cleanup, render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { Reply, serve } from './serve.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p }));

import QuickSupportTab from '../../../src/lib/settings/tabs/QuickSupportTab.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';

const FORM = '/api/support/feedback/form';
const OFFER = '/api/support/companion-offer';
interface Form {
	enabled: boolean;
	questions: { id?: string }[];
}

beforeEach(() => {
	session.permissions = ['server.config'];
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	session.permissions = [];
});

test('questions stay saved with their ids when the offer is not', async () => {
	let offerStatus = 500;
	const server = serve({
		[`GET ${FORM}`]: new Reply({ success: true, form: { enabled: false, questions: [] } }),
		[`PUT ${FORM}`]: (body: unknown) => {
			const form = body as Form;
			return new Reply({
				success: true,
				form: { ...form, questions: form.questions.map((q, i) => ({ ...q, id: q.id ?? `q${i + 1}` })) }
			});
		},
		[`GET ${OFFER}`]: new Reply({ success: true, enabled: true }),
		[`PUT ${OFFER}`]: () => new Reply({ success: offerStatus === 200, enabled: false }, offerStatus)
	});
	const user = userEvent.setup();
	render(QuickSupportTab);
	const [ask, offer] = (await screen.findAllByRole('checkbox')) as [HTMLElement, HTMLElement];
	await user.click(ask);
	await user.click(offer);
	await user.click(screen.getByRole('button', { name: 'Save changes' }));
	await vi.waitFor(() =>
		expect(screen.getByRole('region', { name: 'Unsaved changes' })).toHaveTextContent('1 unsaved change')
	);
	expect(ask).toBeChecked();
	expect(offer).not.toBeChecked();

	// The next save of the questions sends the ids they got
	offerStatus = 200;
	await user.click(ask);
	await user.click(screen.getByRole('button', { name: 'Save changes' }));
	await vi.waitFor(() => expect(server.sent('PUT', FORM)).toHaveLength(2));
	expect((server.sent('PUT', FORM)[1] as Form).questions.map((q) => q.id)).toEqual(['q1', 'q2']);
});
