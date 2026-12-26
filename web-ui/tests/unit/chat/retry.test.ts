/**
 * A message that couldn't go out keeps its files and the message it
 * answers: they show on it, and Retry sends them again.
 */
import { render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, expect, test, vi } from 'vitest';
import { chat } from '../../../src/lib/chat/client.svelte.ts';
import Thread from '../../../src/lib/chat/Thread.svelte';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));

afterEach(() => {
	vi.restoreAllMocks();
	chat.stop();
});

test('Retry sends the files and the reply again', async () => {
	chat.me = { id: 1, name: 'Admin', username: 'admin' };
	const send = vi.spyOn(chat, 'send').mockReturnValue(false);
	const file = {
		id: 'f1',
		name: 'log.txt',
		type: 'text/plain',
		size_bytes: 5,
		url: '/api/chat/files/f1'
	};
	const quote = { id: '7', from_name: 'Ana', preview: 'Which one?' };
	chat.sendMessage('c1', '', { replyTo: quote, attachments: [file] });
	render(Thread, { props: { conv: 'c1', target: 'Ana', onmanagecanned: () => {} } });
	expect(screen.getByText('log.txt')).toBeInTheDocument();

	send.mockClear().mockReturnValue(true);
	await userEvent.setup().click(screen.getByRole('button', { name: 'actions.retry' }));
	expect(send).toHaveBeenCalledWith(
		expect.objectContaining({ type: 'send', text: '', reply_to: '7', attachments: ['f1'] })
	);
	expect(chat.thread('c1').messages).toHaveLength(1);
});
