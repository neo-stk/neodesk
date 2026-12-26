/**
 * The chat's notification options: an option that can't be saved goes back
 * to its stored value, also when the next one was chosen meanwhile.
 */
import { render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { expect, test, vi } from 'vitest';

const apiMock = vi.hoisted(() => ({ saveMySettings: vi.fn() }));
vi.mock('../../../src/lib/chat/api.ts', () => apiMock);

import ChatSettingsMenu from '../../../src/lib/chat/ChatSettingsMenu.svelte';
import { chat } from '../../../src/lib/chat/client.svelte.ts';

test('a failed save takes back its own option only', async () => {
	const answers: ((ok: boolean) => void)[] = [];
	apiMock.saveMySettings.mockImplementation(
		() => new Promise<void>((done, fail) => answers.push((ok) => (ok ? done() : fail(new Error('offline')))))
	);
	chat.settings = { browser: false, sound: false, mail: false };
	render(ChatSettingsMenu);
	await userEvent.click(screen.getByRole('button'));
	const sound = screen.getByRole('menuitemcheckbox', { name: /sound/i });
	const mail = screen.getByRole('menuitemcheckbox', { name: /mail/i });

	await userEvent.click(sound);
	await userEvent.click(mail);
	answers[0]?.(false);
	await vi.waitFor(() => expect(answers).toHaveLength(2));
	expect(apiMock.saveMySettings).toHaveBeenLastCalledWith({ browser: false, sound: false, mail: true });
	answers[1]?.(true);
	await vi.waitFor(() => expect(sound).not.toBeChecked());
	expect(mail).toBeChecked();

	await userEvent.click(mail);
	await vi.waitFor(() => expect(answers).toHaveLength(3));
	answers[2]?.(false);
	await vi.waitFor(() => expect(mail).toBeChecked());
});
