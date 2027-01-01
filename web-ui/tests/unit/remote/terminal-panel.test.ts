/**
 * The viewer's terminal panel (lib/remote/terminal/TerminalPanel.svelte):
 * an account the server gives no shell on the device is told so, and no
 * terminal starts; an account that may gets the terminal and Files.
 */
import { render, screen } from '@testing-library/svelte';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { setStrings } from '#lib/i18n/i18n.svelte.ts';
import { session as signedIn } from '#lib/state/session.svelte.ts';

const getShell = vi.hoisted(() => vi.fn());
vi.mock('#lib/api/shell.ts', () => ({ getShell }));
vi.mock('#lib/remote/terminal/Terminal.svelte', async () => ({
	default: (await import('./TerminalStub.svelte')).default
}));

const { default: TerminalPanel } = await import('../../../src/lib/remote/terminal/TerminalPanel.svelte');

function viewer() {
	return {
		terminalConnection: () => ({ deviceId: '245884134', myName: 'admin' }),
		terminalState: vi.fn(),
		openSheet: vi.fn()
	};
}
const session = {
	deviceId: '245884134',
	deviceName: 'db-1',
	terminalPassword: '',
	terminalStop: null as null | (() => void)
};

beforeEach(() => setStrings('en', 'ltr', {}));
afterEach(() => vi.clearAllMocks());

test('an account without the shell permission is told so and gets no terminal', async () => {
	getShell.mockResolvedValue({ may_shell: false, shell_user: 'ops', headless: true });
	const v = viewer();
	render(TerminalPanel, { props: { viewer: v as never, session: session as never, active: true } });
	expect(await screen.findByText("Your account can't open a shell on this device.")).toBeVisible();
	expect(screen.queryByRole('region', { name: 'Shell on db-1' })).toBeNull();
	expect(screen.queryByRole('button', { name: /Files/ })).toBeNull();
	expect(v.terminalState).toHaveBeenCalledWith(session, 'error');
});

test('an account with it gets the terminal and Files', async () => {
	getShell.mockResolvedValue({ may_shell: true, shell_user: 'ops', headless: true });
	render(TerminalPanel, { props: { viewer: viewer() as never, session: session as never, active: true } });
	expect(await screen.findByRole('region', { name: 'Shell on db-1' })).toBeVisible();
	expect(screen.getByText('Shell on db-1 as ops')).toBeVisible();
	expect(screen.getByRole('button', { name: /Files/ })).toBeVisible();
	expect(screen.queryByText("Your account can't open a shell on this device.")).toBeNull();
});

test('an account with the shell permission alone gets Files only without a desktop', async () => {
	signedIn.permissions = ['device.view', 'device.shell'];
	getShell.mockResolvedValue({ may_shell: true, shell_user: 'ops', headless: false });
	const mac = render(TerminalPanel, {
		props: { viewer: viewer() as never, session: session as never, active: true }
	});
	expect(await screen.findByText('Shell on db-1 as ops')).toBeVisible();
	expect(screen.queryByRole('button', { name: /Files/ })).toBeNull();
	mac.unmount();
	getShell.mockResolvedValue({ may_shell: true, shell_user: 'ops', headless: true });
	render(TerminalPanel, { props: { viewer: viewer() as never, session: session as never, active: true } });
	expect(await screen.findByRole('button', { name: /Files/ })).toBeVisible();
	signedIn.permissions = [];
});

test("Disconnect in the viewer's bar ends the panel's shell", async () => {
	getShell.mockResolvedValue({ may_shell: true, shell_user: 'ops', headless: true });
	render(TerminalPanel, { props: { viewer: viewer() as never, session: session as never, active: true } });
	const region = await screen.findByRole('region', { name: 'Shell on db-1' });
	expect(session.terminalStop).toBeTypeOf('function');
	session.terminalStop!();
	await vi.waitFor(() => expect(region).toHaveTextContent('disconnected'));
});
