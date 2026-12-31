/**
 * The session controls in the viewer's bar for a streaming session: what a
 * watch-only guest is offered (nothing that sends input to the device) next
 * to what a signed-in operator gets, and settings that show up in the bar
 * while they are on and switch off from there.
 */
import { fireEvent, render, screen, within } from '@testing-library/svelte';
import { describe, expect, test, vi } from 'vitest';
import { CDAPSession } from '../../../src/lib/remote/client/cdap-adapter.ts';
import { FakeClient } from './fake-client.ts';

vi.mock('../../../src/lib/remote/viewer-client.ts', () => ({
	createClient: (canvas: HTMLCanvasElement, opts: Record<string, unknown>) => new FakeClient(canvas, opts),
	fileSheet: () => null,
	touchInput: () => null,
	videoDecodingSupported: () => true
}));
vi.mock('../../../src/lib/api/devices.ts', () => ({ getDevice: vi.fn(async () => ({})) }));
vi.mock('../../../src/lib/api/remote.ts', () => ({
	acceptCertificate: vi.fn(),
	getBillingCheck: vi.fn(async () => null),
	getConnectPassword: vi.fn(async () => ''),
	getPendingBillingSession: vi.fn(async () => null),
	submitWorkReport: vi.fn()
}));

const { Viewer } = await import('../../../src/lib/remote/viewer.svelte.ts');
const { default: ControlsRow } = await import('../../../src/lib/remote/viewer/ControlsRow.svelte');
type ViewerData = ConstructorParameters<typeof Viewer>[0]['data'];

/** A control in the bar by its accessible name (its word), or null */
const button = (name: string) => screen.queryByRole('button', { name });

function streamingViewer(capabilities: ViewerData['capabilities']) {
	const d = {
		success: true,
		device_id: '900100012',
		device: { name: 'demo-build-server', platform: 'Ubuntu 24.04' },
		capabilities,
		server_pub_key: 'KEY',
		connection: null,
		guest_token: capabilities.guest_access ? 'tok' : '',
		mock_remote: null,
		user: capabilities.guest_access ? null : { id: 1, name: 'demo_ui_admin' },
		csrf_token: ''
	} as ViewerData;
	const v = new Viewer({ data: d, onleave: () => {} });
	v.open(d.device_id, d.device.name, d.device.platform);
	const s = v.sessions[0]!;
	v.attach(s, document.createElement('canvas'));
	(s.client as unknown as FakeClient).emit('session_start');
	return v;
}

describe('remote viewer controls', () => {
	test('what the computer does not allow is greyed out in Settings and says so', async () => {
		const v = streamingViewer({ transport: 'rd' });
		render(ControlsRow, { viewer: v, id: 'ctl' });
		const c = v.sessions[0]!.client as unknown as FakeClient;
		await fireEvent.click(button('Settings')!);
		const item = (name: string) => screen.getByRole('menuitemcheckbox', { name });
		expect(item('Block user input')).toBeEnabled();
		for (const permission of [7, 8]) c.emit('permission', { permission, enabled: false });
		await vi.waitFor(() => expect(item('Block user input')).toBeDisabled());
		expect(item('Privacy mode')).toBeDisabled();
		expect(item('Privacy mode')).toHaveAccessibleDescription("This computer doesn't allow it");
		expect(item('Lock after session')).toBeEnabled();
	});

	test('a watch-only guest gets no control that sends input to the device', () => {
		const v = streamingViewer({
			transport: 'rd',
			guest_access: true,
			guest_view_only: true,
			guest_peer_ids: ['900100012']
		});
		render(ControlsRow, { viewer: v, id: 'ctl' });
		expect(button('Keyboard')).toBeNull();
		expect(button('Chat')).toBeNull();
		expect(button('Files')).toBeNull();
		expect(button('View only')).toBeNull();
		// Watching and leaving stay
		expect(button('Settings')).toBeInTheDocument();
		expect(button('More')).toBeInTheDocument();
		expect(button('Disconnect')).toBeInTheDocument();
	});

	test('an operator gets Keyboard, Settings, Chat, Files and More, each with its word and a tooltip, and no switched-on settings yet', () => {
		const v = streamingViewer({ transport: 'rd' });
		render(ControlsRow, { viewer: v, id: 'ctl' });
		const tips: Record<string, string> = {
			Keyboard: 'Ctrl+Alt+Del, the Windows key and typing text',
			Settings: 'Picture quality, view only, privacy mode, recording and more',
			Chat: 'Chat with the person at the device',
			Files: 'Copy files to and from the device',
			More: 'Session info, refresh the screen, restart the device',
			Disconnect: 'End the session with this device'
		};
		for (const [name, tip] of Object.entries(tips)) {
			const b = button(name)!;
			// The word is on the button itself, not only in the tooltip
			expect(b.textContent).toContain(name);
			expect(b).toHaveAttribute('title', tip);
		}
		expect(screen.queryByTitle('View only')).toBeNull();
		expect(screen.queryByTitle('Turn sound on')).toBeNull();
		expect(screen.queryByTitle('Stop recording')).toBeNull();
	});

	test('a terminal session gets Files, More and Disconnect, and none of the screen controls', () => {
		const d = {
			success: true,
			device_id: '245884134',
			device: { name: 'db-1', platform: 'Linux' },
			capabilities: { transport: 'rd' },
			server_pub_key: 'KEY',
			connection: null,
			guest_token: '',
			mock_remote: null,
			user: { id: 1, name: 'demo_ui_admin' },
			csrf_token: ''
		} as ViewerData;
		const v = new Viewer({ data: d, onleave: () => {} });
		v.open(d.device_id, d.device.name, d.device.platform, { kind: 'terminal' });
		render(ControlsRow, { viewer: v, id: 'ctl' });
		for (const gone of ['Keyboard', 'Settings', 'Chat']) expect(button(gone), gone).toBeNull();
		for (const kept of ['Files', 'More', 'Disconnect']) expect(button(kept), kept).toBeInTheDocument();
		// Disconnect ends the shell through its panel
		const stop = vi.fn();
		v.sessions[0]!.terminalStop = stop;
		v.disconnect();
		expect(stop).toHaveBeenCalledOnce();
		expect(v.sessions[0]!.endedBy).toBe('user');
	});

	test('Alt+Tab from the Keyboard menu goes to a CDAP device', async () => {
		const v = streamingViewer({ transport: 'cdap' });
		const s = v.sessions[0]!;
		const canvas = document.createElement('canvas');
		canvas.tabIndex = 0;
		document.body.append(canvas);
		const session = new CDAPSession(canvas, { deviceId: s.deviceId });
		const sent: unknown[] = [];
		session._send = (m: unknown) => void sent.push(m);
		session._connected = true;
		(s.client as unknown as { input: unknown }).input = session.input;
		s.focus = { canvas: () => canvas.focus(), reconnect: () => {} } as typeof s.focus;
		render(ControlsRow, { viewer: v, id: 'ctl' });
		await fireEvent.click(button('Keyboard')!);
		await fireEvent.click(await screen.findByRole('menuitem', { name: 'Alt+Tab' }));
		expect(sent).toMatchObject([
			{ code: 'Tab', down: true, modifiers: { alt: true } },
			{ code: 'Tab', down: false }
		]);
		canvas.remove();
	});

	test('view only shows in the bar while it is on, and a click there turns it off', async () => {
		const v = streamingViewer({ transport: 'rd' });
		render(ControlsRow, { viewer: v, id: 'ctl' });
		const c = v.sessions[0]!.client as unknown as FakeClient;
		v.toggleViewOnly();
		const btn = await screen.findByTitle('View only');
		expect(btn).toHaveAttribute('aria-pressed', 'true');
		await fireEvent.click(btn);
		expect(c.setViewOnly).toHaveBeenLastCalledWith(false);
		await vi.waitFor(() => expect(screen.queryByTitle('View only')).toBeNull());
	});

	test('muted sound shows in the bar, and a click there turns it on again', async () => {
		const v = streamingViewer({ transport: 'rd' });
		render(ControlsRow, { viewer: v, id: 'ctl' });
		const c = v.sessions[0]!.client as unknown as FakeClient;
		v.toggleAudio();
		await fireEvent.click(await screen.findByTitle('Turn sound on'));
		expect(c.setAudioMuted).toHaveBeenLastCalledWith(false);
		await vi.waitFor(() => expect(screen.queryByTitle('Turn sound on')).toBeNull());
	});

	test('what the device turned off for the account cannot be used: view only stays, no file sheet', async () => {
		const v = streamingViewer({ transport: 'rd' });
		render(ControlsRow, { viewer: v, id: 'ctl' });
		const c = v.sessions[0]!.client as unknown as FakeClient;
		expect(button('Files')).toBeEnabled();
		c.emit('permission', { permission: 0, enabled: false });
		c.emit('permission', { permission: 4, enabled: false });
		await vi.waitFor(() => expect(screen.getByTitle('View only')).toBeDisabled());
		expect(screen.getByTitle('View only')).toHaveAttribute('aria-pressed', 'true');
		expect(button('Files')).toBeDisabled();
	});

	test('Settings holds every on/off option of the session, each with an icon and a line that says what it does', async () => {
		const v = streamingViewer({ transport: 'rd' });
		render(ControlsRow, { viewer: v, id: 'ctl' });
		await fireEvent.click(button('Settings')!);
		const lines: Record<string, [string, string]> = {
			'View only': ['See the screen without controlling it', 'visibility'],
			'Block user input': ["People at the device can't use their mouse or keyboard", 'block'],
			'Privacy mode': ['The screen at the device goes dark while you work', 'visibility_off'],
			'Record the session': ['Keeps a video of this session on the server', 'radio_button_checked'],
			'Disable clipboard': ['Copy and paste between the two computers stops', 'content_paste_off'],
			'Lock after session': ['The device locks when you disconnect', 'lock']
		};
		for (const [name, [line, icon]] of Object.entries(lines)) {
			const item = await screen.findByRole('menuitemcheckbox', { name });
			expect(item).toHaveAccessibleDescription(line);
			expect(item.querySelector('.material-icons.lead')).toHaveTextContent(icon);
		}
		// Switching one on keeps the menu open and shows it in the bar
		const c = v.sessions[0]!.client as unknown as FakeClient;
		await fireEvent.click(screen.getByRole('menuitemcheckbox', { name: 'View only' }));
		expect(c.setViewOnly).toHaveBeenLastCalledWith(true);
		expect(screen.getByRole('menuitemcheckbox', { name: 'View only' })).toHaveAttribute(
			'aria-checked',
			'true'
		);
	});

	test('Show advanced settings opens frame rate, keyboard mode and codec in the Settings menu', async () => {
		localStorage.removeItem('nd_viewer_view_advanced');
		const v = streamingViewer({ transport: 'rd' });
		render(ControlsRow, { viewer: v, id: 'ctl' });
		await fireEvent.click(button('Settings')!);
		expect(screen.queryByText('Frame rate')).toBeNull();
		const show = await screen.findByRole('menuitem', { name: 'Show advanced settings' });
		expect(show).toHaveAttribute('aria-expanded', 'false');
		expect(show).toHaveAccessibleDescription('Frame rate, keyboard mode and codec');
		await fireEvent.click(show);
		expect(await screen.findByText('Frame rate')).toBeInTheDocument();
		expect(screen.getByRole('menuitem', { name: 'Hide advanced settings' })).toHaveAttribute(
			'aria-expanded',
			'true'
		);
	});

	test('More holds actions only: the on/off options live in Settings', async () => {
		const v = streamingViewer({ transport: 'rd' });
		render(ControlsRow, { viewer: v, id: 'ctl' });
		await fireEvent.click(button('More')!);
		expect(await screen.findByRole('menuitem', { name: 'Session info' })).toBeInTheDocument();
		expect(screen.queryAllByRole('menuitemcheckbox')).toHaveLength(0);
	});

	test('a narrow bar gives way step by step: the package, the words, Chat and Files, then Full screen go into More, Disconnect stays whole', async () => {
		const v = streamingViewer({ transport: 'rd' });
		// After the viewer's own check (none in these tests) has come back
		await new Promise((r) => setTimeout(r, 0));
		v.billingCheck = { allowed: true, contract_id: 7, package_name: 'Business Care', remaining_minutes: 940 };
		const pkg = /^Business Care, 15/;
		const { container, rerender } = render(ControlsRow, {
			viewer: v,
			id: 'ctl',
			compact: 0,
			ontogglefullscreen: () => {}
		});
		const more = async () => {
			await fireEvent.click(button('More')!);
			return screen.findByRole('menu');
		};
		expect(screen.getByText(pkg)).toBeInTheDocument();
		expect(screen.getByRole('button', { name: /Full screen/ })).toBeInTheDocument();

		await rerender({ compact: 1 });
		const menu1 = await more();
		// The package heads the session's items in More, and is gone from the bar
		expect(within(menu1).getByRole('group', { name: pkg })).toContainElement(
			within(menu1).getByRole('menuitem', { name: 'Session info' })
		);
		expect(container.querySelector('.package-badge')).toBeNull();
		await fireEvent.keyDown(menu1, { key: 'Escape' });

		await rerender({ compact: 2 });
		expect(container.querySelector('.controls')).toHaveClass('icons-only');
		expect(button('Chat')).toBeInTheDocument();

		await rerender({ compact: 3 });
		expect(button('Chat')).toBeNull();
		expect(button('Files')).toBeNull();

		await rerender({ compact: 4 });
		expect(screen.queryByRole('button', { name: /Full screen/ })).toBeNull();
		const menu4 = await more();
		for (const name of ['Chat', 'File transfer', 'Full screen'])
			expect(within(menu4).getByRole('menuitem', { name })).toBeInTheDocument();
		// Disconnect keeps its word at every step
		expect(button('Disconnect')).toHaveClass('keeps-word');
	});
});
