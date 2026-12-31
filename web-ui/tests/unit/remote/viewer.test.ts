/**
 * The viewer's sessions with a fake transport client: the connecting steps,
 * the password prompt, streaming, the ways a session ends or fails, cancel,
 * reconnect (a new client; the old one's late events are ignored), tabs and
 * the guest allowlist.
 */
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { flushSync } from 'svelte';

type Listener = (...args: unknown[]) => void;

class FakeClient {
	static made: FakeClient[] = [];
	listeners = new Map<string, Listener[]>();
	disconnected = false;
	viewOnly = false;
	renderer = { resize: vi.fn(), canvasToRemote: vi.fn(() => ({ x: 0, y: 0 })) };
	input = { sendMessage: vi.fn() };
	sent: string[] = [];
	_state = 'idle';
	constructor(
		public canvas: HTMLCanvasElement,
		public opts: Record<string, unknown>
	) {
		FakeClient.made.push(this);
	}
	on(ev: string, fn: Listener) {
		this.listeners.set(ev, [...(this.listeners.get(ev) ?? []), fn]);
	}
	emit(ev: string, ...args: unknown[]) {
		for (const fn of this.listeners.get(ev) ?? []) fn(...args);
	}
	connect = vi.fn(async () => {});
	disconnect = vi.fn(() => {
		this.disconnected = true;
	});
	authenticate = vi.fn();
	askWithoutPassword = vi.fn(async () => {});
	submit2FA = vi.fn();
	sendChat = vi.fn((t: string) => this.sent.push(t));
	sendCtrlAltDel = vi.fn();
	setAudioMuted = vi.fn();
	setSessionActive = vi.fn();
	setQualityPreset = vi.fn();
	setScaleMode = vi.fn();
	setCodec = vi.fn();
	setBlockInput = vi.fn();
	setViewOnly = vi.fn();
	setDisableClipboard = vi.fn();
	sendClipboard = vi.fn(async () => true);
	getMonitors = () => [];
	switchMonitor = vi.fn();
	toggleVirtualDisplay = vi.fn();
	selectWindowsSession = vi.fn();
}

// The recording rule asks the server; here nothing must be recorded
vi.mock('../../../src/lib/remote/recording/provider.ts', () => ({
	prepare: vi.fn(async () => {}),
	takePrepared: vi.fn(() => null),
	ruleOf: vi.fn(async () => ({ may_record: true, must_record: false, mode: 'on_request' })),
	unavailable: (err: unknown) => err
}));

const touchHook = vi.hoisted(() => ({ ctor: null as (new (...args: unknown[]) => unknown) | null }));
const fileSheetHook = vi.hoisted(() => ({ sheet: null as Record<string, unknown> | null }));
vi.mock('../../../src/lib/remote/viewer-client.ts', () => ({
	createClient: (canvas: HTMLCanvasElement, opts: Record<string, unknown>) => new FakeClient(canvas, opts),
	fileSheet: () => fileSheetHook.sheet,
	touchInput: () => touchHook.ctor,
	videoDecodingSupported: () => true
}));
vi.mock('../../../src/lib/api/devices.ts', () => ({ getDevice: vi.fn(async () => ({})) }));
vi.mock('../../../src/lib/api/remote.ts', () => ({
	acceptCertificate: vi.fn(),
	getBillingCheck: vi.fn(async () => null),
	getPendingBillingSession: vi.fn(async () => null),
	submitWorkReport: vi.fn()
}));
vi.mock('../../../src/lib/api/onboard.ts', () => ({
	takeDevicePassword: vi.fn(async () => ({ password: '', session: null }))
}));
/** Device passwords remembered in this browser */
const remembered = vi.hoisted(() => new Map<string, string>());
vi.mock('../../../src/lib/remote/secure-store.ts', () => ({
	secureStore: () => ({
		loadPeerPassword: async (id: string) => remembered.get(id) ?? '',
		savePeerPassword: async (id: string, pw: string) => void remembered.set(id, pw),
		clearPeerPassword: async (id: string) => void remembered.delete(id)
	})
}));

const { Viewer } = await import('../../../src/lib/remote/viewer.svelte.ts');
const { ReasonError } = await import('../../../src/lib/remote/failures.ts');
const { dialogRequests } = await import('#lib/ui/dialogs.svelte.ts');
const { prepare, takePrepared } = await import('../../../src/lib/remote/recording/provider.ts');
const devicesApi = await import('../../../src/lib/api/devices.ts');
const onboardApi = await import('../../../src/lib/api/onboard.ts');
type ViewerData = ConstructorParameters<typeof Viewer>[0]['data'];

function data(extra: Partial<ViewerData> = {}): ViewerData {
	return {
		success: true,
		device_id: '900100012',
		device: { name: 'demo-build-server', platform: 'Ubuntu 24.04' },
		capabilities: { transport: 'rd' },
		server_pub_key: 'KEY',
		connection: null,
		guest_token: '',
		mock_remote: null,
		user: { id: 1, name: 'demo_ui_admin' },
		csrf_token: '',
		...extra
	} as ViewerData;
}

function setup(d = data()) {
	const leave = vi.fn();
	const v = new Viewer({ data: d, onleave: leave });
	v.open(d.device_id, d.device.name, d.device.platform);
	const s = v.sessions[0]!;
	v.attach(s, document.createElement('canvas'));
	return { v, s, c: FakeClient.made.at(-1)!, leave };
}

beforeEach(() => {
	FakeClient.made = [];
	vi.useFakeTimers();
});
afterEach(() => vi.useRealTimers());

describe('remote viewer sessions', () => {
	test('connects with the server key and the account name, then walks the steps', async () => {
		const { s, c } = setup();
		// The rule check before connecting answers first
		for (let i = 0; i < 5; i++) await Promise.resolve();
		expect(c.connect).toHaveBeenCalled();
		expect(c.opts).toMatchObject({ deviceId: '900100012', serverPubKey: 'KEY', myName: 'demo_ui_admin' });
		expect(s.view).toBe('connecting');
		expect(s.stepId).toBe('find');
		c.emit('log', 'Requesting relay (uuid: x)...');
		expect(s.stepId).toBe('route');
		expect(s.statusText).toBe('Setting up the connection through the relay server.');
		// Steps never go back
		c.emit('log', 'Connecting to rendezvous server...');
		expect(s.stepId).toBe('route');
		c.emit('state', 'waiting_password');
		expect(s.stepId).toBe('accept');
	});

	test('a long wait on one step shows what may be wrong', () => {
		const { s, c } = setup();
		c.emit('state', 'waiting_password');
		expect(s.slowHint).toBe('');
		vi.advanceTimersByTime(8000);
		expect(s.slowHint).toMatch(/may be asleep, or someone has to accept/);
	});

	test('password prompt, sign-in, then the picture', async () => {
		const { s, c } = setup();
		c.emit('password_required');
		// The form shows once the server said there is no quick support session to wait for (L551)
		await vi.waitFor(() => expect(s.view).toBe('password'));
		s.password = 'demo';
		c.emit('login_error', 'Wrong Password');
		expect(s.loginError).toBe('That password was not accepted. Check it and try again.');
		expect(s.password).toBe('');
		c.emit('login_success');
		expect(s.view).toBe('connecting');
		expect(s.stepId).toBe('screen');
		c.emit('state', 'streaming');
		c.emit('session_start');
		expect(s.view).toBe('streaming');
		expect(s.everStreamed).toBe(true);
		expect(c.setSessionActive).toHaveBeenLastCalledWith(true);
	});

	test('with no password at hand the viewer asks the device without one, once, and keeps the form (L515)', async () => {
		remembered.clear();
		const { s, c } = setup();
		c.emit('password_required');
		await vi.waitFor(() => expect(c.askWithoutPassword).toHaveBeenCalledTimes(1));
		expect(s.view).toBe('password');
		expect(c.authenticate).not.toHaveBeenCalled();
	});

	test('a remembered password goes without asking the device first (L515)', async () => {
		remembered.clear();
		remembered.set('900100012', 'old-pw');
		const { s, c } = setup();
		c.emit('password_required');
		// The viewer fills the field and asks in the same step: by now it would have asked
		await vi.waitFor(() => expect(s.password).toBe('old-pw'));
		expect(c.askWithoutPassword).not.toHaveBeenCalled();
	});

	test("a quick support session's password is sent at once and never stored in the browser", async () => {
		remembered.clear();
		remembered.set('900100012', 'old-pw');
		vi.mocked(onboardApi.takeDevicePassword).mockResolvedValueOnce({
			password: 'qs-pw',
			session: { name: 'Ana', status: 'allowed' }
		});
		const { s, c } = setup();
		c.emit('password_required');
		await vi.waitFor(() => expect(c.authenticate).toHaveBeenCalledWith('qs-pw'));
		expect(onboardApi.takeDevicePassword).toHaveBeenCalledWith('900100012');
		expect(s.remember).toBe(false);
		c.emit('login_success');
		await vi.waitFor(() => expect(remembered.has('900100012')).toBe(false));
	});

	test('a guest has no quick support session, so the viewer asks for no handed password (L429)', async () => {
		vi.mocked(onboardApi.takeDevicePassword).mockClear();
		remembered.clear();
		remembered.set('900100012', 'old-pw');
		const { s, c } = setup(data({ user: null, guest_token: 'guest-token' }));
		c.emit('password_required');
		await vi.waitFor(() => expect(s.password).toBe('old-pw'));
		expect(onboardApi.takeDevicePassword).not.toHaveBeenCalled();
	});

	test('a remembered password the device refuses is forgotten', async () => {
		remembered.clear();
		remembered.set('900100012', 'old-pw');
		const { v, s, c } = setup();
		c.emit('password_required');
		await vi.waitFor(() => expect(s.password).toBe('old-pw'));
		expect(s.remember).toBe(true);
		v.authenticate(s);
		c.emit('login_error', 'Wrong Password');
		await vi.waitFor(() => expect(remembered.has('900100012')).toBe(false));
		expect(s.remember).toBe(false);
	});

	test('a typed password the device refuses leaves the remembered one alone', async () => {
		remembered.clear();
		remembered.set('900100012', 'old-pw');
		const { v, s, c } = setup();
		c.emit('password_required');
		await vi.waitFor(() => expect(s.password).toBe('old-pw'));
		s.password = 'typo';
		v.authenticate(s);
		c.emit('login_error', 'Wrong Password');
		await Promise.resolve();
		expect(remembered.get('900100012')).toBe('old-pw');
	});

	test('a failure says what happened and keeps the details', () => {
		const { s, c } = setup();
		// The client says why; the message stays for Details (L556)
		c.emit('error', 'Connection refused: Device offline', { reason: 'device_offline' });
		expect(s.view).toBe('failed');
		expect(s.statusText).toBe('demo-build-server is offline.');
		expect(s.tryText).toMatch(/Turn it on or wake it up/);
		expect(s.endInfo?.reason).toBe('Connection refused: Device offline');
	});

	test('a device whose identity or encryption fails ends in a failure, not a warning to dismiss', () => {
		const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
		const a = setup();
		a.c.emit('error', 'Handshake failed: the device signature does not match its key', {
			reason: 'insecure'
		});
		expect(a.s.view).toBe('failed');
		expect(a.s.statusText).toBe(
			'The connection to demo-build-server was stopped because it could not be secured.'
		);
		expect(a.s.tryText).toMatch(/No password was sent/);

		for (const ev of ['signature_warning', 'encryption_warning']) {
			const b = setup();
			b.c.emit('password_required');
			b.c.emit(ev, 'Ed25519 signature verification failed. Connection may be intercepted.');
			expect(b.s.view).toBe('failed');
			expect(b.c.disconnected).toBe(true);
		}
		expect(warn).toHaveBeenCalled();
	});

	test('a drop after the picture is a drop, not "closed before it answered"', () => {
		const { s, c } = setup();
		c.emit('state', 'streaming');
		c.emit('disconnected', 'Relay connection closed (WebSocket 1006)', { closeCode: 1006 });
		expect(s.view).toBe('failed');
		expect(s.outcomeKind).toBe('dropped');
	});

	test('Disconnect ends the session by you; Cancel while connecting says so', () => {
		const a = setup();
		a.c.emit('state', 'streaming');
		a.v.disconnect();
		expect(a.c.disconnected).toBe(true);
		a.c.emit('state', 'disconnected');
		vi.advanceTimersByTime(1);
		expect(a.s.view).toBe('ended');
		expect(a.s.statusText).toBe('You ended the session with demo-build-server.');

		const b = setup();
		b.v.cancel(b.s);
		expect(b.s.view).toBe('ended');
		expect(b.s.statusText).toBe('You cancelled the connection.');
	});

	test('Reconnect starts a new client; the old one cannot change the screen any more', () => {
		const { v, s, c } = setup();
		c.emit('error', 'timeout');
		v.reconnect(s);
		const next = FakeClient.made.at(-1)!;
		expect(next).not.toBe(c);
		expect(c.disconnected).toBe(true);
		expect(s.view).toBe('connecting');
		c.emit('error', 'Connection refused: Device offline');
		expect(s.view).toBe('connecting');
		next.emit('session_start');
		expect(s.view).toBe('streaming');
	});

	test('tabs: one per device, closing the last leaves the viewer', () => {
		const { v, leave } = setup();
		v.open('900100001');
		expect(v.sessions.map((x) => x.deviceId)).toEqual(['900100012', '900100001']);
		expect(v.activeId).toBe('900100001');
		v.open('900100012');
		expect(v.sessions).toHaveLength(2);
		expect(v.activeId).toBe('900100012');
		v.close('900100012');
		expect(v.activeId).toBe('900100001');
		expect(leave).not.toHaveBeenCalled();
		v.close('900100001');
		expect(leave).toHaveBeenCalledOnce();
	});

	test('a guest link opens only its own devices', () => {
		const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
		const { v } = setup(
			data({ capabilities: { transport: 'rd', guest_access: true, guest_peer_ids: ['900100012'] } })
		);
		v.open('900100001');
		expect(v.sessions.map((x) => x.deviceId)).toEqual(['900100012']);
		expect(warn).toHaveBeenCalled();
	});

	test('a watch-only guest link starts the client in view only, and the guest cannot turn it off', () => {
		const { v, s, c } = setup(
			data({
				capabilities: {
					transport: 'rd',
					guest_access: true,
					guest_view_only: true,
					guest_peer_ids: ['900100012']
				}
			})
		);
		expect(c.opts.viewOnly).toBe(true);
		expect(c.setViewOnly).toHaveBeenCalledWith(true);
		expect(s.viewOnly).toBe(true);
		c.emit('state', 'streaming');
		c.emit('session_start');
		v.toggleViewOnly();
		expect(c.setViewOnly).not.toHaveBeenCalledWith(false);
		expect(s.viewOnly).toBe(true);
		v.ctrlAltDel();
		v.setToggle('blockInput', true);
		expect(c.sendCtrlAltDel).not.toHaveBeenCalled();
		expect(c.setBlockInput).not.toHaveBeenCalled();
		expect(v.typeText('rm -rf /')).toBe(false);
	});

	test('an operator starts with input on', () => {
		const { s, c } = setup();
		expect(c.opts.viewOnly).toBe(false);
		expect(c.setViewOnly).not.toHaveBeenCalled();
		expect(s.viewOnly).toBe(false);
	});

	test('Disable clipboard stays on for the new client after a reconnect', () => {
		const { v, s, c } = setup();
		v.setToggle('disableClipboard', true);
		expect(c.setDisableClipboard).toHaveBeenCalledWith(true);
		v.reconnect(s);
		const next = FakeClient.made.at(-1)!;
		expect(next).not.toBe(c);
		expect(next.setDisableClipboard).toHaveBeenCalledWith(true);
	});

	test('chat goes to the device and replies show in the session', () => {
		const { v, s, c } = setup();
		expect(v.sendChat(s, '  hello ')).toBe(true);
		expect(c.sent).toEqual(['hello']);
		c.emit('chat', 'hi back');
		flushSync();
		expect(s.chat.map((m) => [m.type, m.text])).toEqual([
			['sent', 'hello'],
			['received', 'hi back']
		]);
		expect(v.sendChat(s, '   ')).toBe(false);
	});

	test('settings go to the client and stay the default for the account', () => {
		const { v, s, c } = setup();
		v.setPref('quality', 'Low');
		expect(c.setQualityPreset).toHaveBeenCalledWith('speed');
		expect(s.prefs.quality).toBe('Low');
		v.setToggle('blockInput', true);
		expect(c.setBlockInput).toHaveBeenCalledWith(true);
		expect(s.toggles.blockInput).toBe(true);
	});
});

describe('a session that must be recorded', () => {
	test('one that ends before its picture ends the recording the server started', async () => {
		const upload = { finish: vi.fn(async () => {}) };
		const { v, s } = setup();
		await vi.advanceTimersByTimeAsync(0);
		vi.mocked(takePrepared).mockReturnValueOnce(upload as never);
		v.cancel(s);
		expect(upload.finish).toHaveBeenCalledExactlyOnceWith('closed', 0);
	});

	test('an RDP try refused for its certificate ends its recording; the one after Trust gets its own', async () => {
		const { v, c } = setup(data({ capabilities: { transport: 'rdp', remote_target: true } }));
		await vi.advanceTimersByTimeAsync(0);
		expect(c.connect).toHaveBeenCalledOnce();
		const upload = { finish: vi.fn(async () => {}) };
		vi.mocked(takePrepared).mockReturnValueOnce(upload as never);
		vi.mocked(prepare).mockClear();
		c.emit('certificate_required', { fingerprint: 'ab' });
		c.emit('error', 'The certificate is not trusted.');
		c.emit('state', 'error');
		expect(upload.finish).toHaveBeenCalledOnce();
		expect(prepare).not.toHaveBeenCalled();
		const ask = dialogRequests.items.at(-1);
		if (ask?.kind === 'confirm') ask.settle(true);
		await vi.advanceTimersByTimeAsync(0);
		expect(prepare).toHaveBeenCalledOnce();
		expect(c.connect).toHaveBeenCalledTimes(2);
		v.closeAll();
	});

	test('a connect that throws ends the recording the server started', async () => {
		const { v, s, c } = setup();
		c.connect.mockRejectedValueOnce(new Error('mesh agent not connected'));
		const upload = { finish: vi.fn(async () => {}) };
		vi.mocked(takePrepared).mockReturnValueOnce(upload as never);
		await vi.advanceTimersByTimeAsync(0);
		expect(s.view).toBe('failed');
		expect(upload.finish).toHaveBeenCalledExactlyOnceWith('closed', 0);
		v.closeAll();
	});

	test('no picture follows once its recording was ended; a reconnect may show one', async () => {
		const { v, s, c } = setup();
		await vi.advanceTimersByTimeAsync(0);
		vi.mocked(takePrepared).mockReturnValueOnce({ finish: vi.fn(async () => {}) } as never);
		c.emit('state', 'disconnected');
		await vi.advanceTimersByTimeAsync(400);
		// The CDAP client connects again by itself after a codec failed
		c.emit('state', 'connecting');
		c.emit('state', 'streaming');
		c.emit('session_start');
		expect(c.disconnect).toHaveBeenCalled();
		await vi.advanceTimersByTimeAsync(0);
		expect(s.view).toBe('failed');
		expect(s.outcomeKind).toBe('recording_required');
		v.reconnect(s);
		await vi.advanceTimersByTimeAsync(0);
		FakeClient.made.at(-1)!.emit('state', 'streaming');
		expect(s.view).toBe('streaming');
		v.closeAll();
	});

	test('a rule the server cannot read is its own failure, and nothing connects', async () => {
		vi.mocked(prepare).mockRejectedValueOnce(new ReasonError('recording_rule_unread', 'Not now.'));
		const { v, s, c } = setup();
		await vi.advanceTimersByTimeAsync(0);
		expect(c.connect).not.toHaveBeenCalled();
		expect(s.view).toBe('failed');
		expect(s.outcomeKind).toBe('recording_rule_unread');
		v.closeAll();
	});

	test('one cancelled while the server starts the recording does not connect, and the recording ends', async () => {
		let answer = () => {};
		vi.mocked(prepare).mockReturnValueOnce(new Promise((done) => (answer = () => done(null))));
		const { v, s, c } = setup();
		v.cancel(s);
		const upload = { finish: vi.fn(async () => {}) };
		vi.mocked(takePrepared).mockReturnValueOnce(upload as never);
		answer();
		await vi.advanceTimersByTimeAsync(0);
		expect(c.connect).not.toHaveBeenCalled();
		expect(upload.finish).toHaveBeenCalledExactlyOnceWith('closed', 0);
	});
});

describe('remote target or device', () => {
	test('a device whose id starts with rt_ is a device when the server says so', async () => {
		vi.mocked(devicesApi.getDevice).mockClear();
		const v = new Viewer({
			data: data({ device_id: 'rt_device1', capabilities: { transport: 'rd' } }),
			onleave: vi.fn()
		});
		v.open('rt_device1');
		await vi.waitFor(() => expect(devicesApi.getDevice).toHaveBeenCalledWith('rt_device1'));
		expect(v.remoteTarget).toBe(false);
	});

	test('a remote target the server names has no device details to load', async () => {
		vi.mocked(devicesApi.getDevice).mockClear();
		const v = new Viewer({
			data: data({ device_id: 'target9', capabilities: { transport: 'rdp', remote_target: true } }),
			onleave: vi.fn()
		});
		v.open('target9');
		await Promise.resolve();
		expect(devicesApi.getDevice).not.toHaveBeenCalled();
		expect(v.remoteTarget).toBe(true);
	});
});

describe('several displays of one device', () => {
	const DISPLAYS = [
		{ idx: 0, name: 'Display 1', x: 0, y: 0, width: 1920, height: 1080, scale: 1, primary: true },
		{ idx: 1, name: 'Display 2', x: 1920, y: 0, width: 1280, height: 1024, scale: 1, primary: false },
		{ idx: 2, name: 'Display 3', x: -1600, y: 180, width: 1600, height: 900, scale: 1, primary: false }
	];

	/** A client of a device with three displays; `together` says whether it streams them at once */
	function streaming(together: boolean) {
		localStorage.setItem('neodesk_remote_displays_1', JSON.stringify({ '900100012': { layout: 'grid' } }));
		const t = setup();
		const c = Object.assign(t.c, {
			getMonitors: () => DISPLAYS.map((d) => ({ ...d, current: d.idx === 0 })),
			getDisplays: () => DISPLAYS,
			canShowDisplaysTogether: () => together,
			setMainDisplay: vi.fn(),
			setBackgroundDisplays: vi.fn(),
			setDisplayBackground: vi.fn(),
			hideDisplay: vi.fn(),
			showDisplay: vi.fn()
		});
		c.emit('state', 'streaming');
		c.emit('session_start');
		return { ...t, c };
	}

	afterEach(() => localStorage.clear());

	test('the layout used last for the device comes back: the session canvas gives way to tiles', () => {
		const { v, s, c } = streaming(true);
		expect(s.together).toBe(true);
		expect(v.tilesShown(s)).toBe(true);
		expect(c.setMainDisplay).toHaveBeenLastCalledWith(null);
		expect(c.setBackgroundDisplays).toHaveBeenCalledWith('live');
		// Display 1 is worked on, the others are in the background
		expect(c.setDisplayBackground).toHaveBeenCalledWith(1, true);
		expect(c.setDisplayBackground).toHaveBeenCalledWith(0, false);
	});

	test('a narrow window shows one display at a time, and the layout returns when it is wide again', () => {
		const { v, s, c } = streaming(true);
		v.setWide(false);
		expect(v.tilesShown(s)).toBe(false);
		expect(c.setMainDisplay).toHaveBeenLastCalledWith(0);
		v.setWide(true);
		expect(v.tilesShown(s)).toBe(true);
	});

	test('an older device switches one display at a time, whatever the layout saved', () => {
		const { v, s } = streaming(false);
		expect(s.together).toBe(false);
		v.setLayout('arranged');
		expect(v.tilesShown(s)).toBe(false);
	});

	test('when the session ends, the windows of its displays close', () => {
		const { s, c } = streaming(true);
		const win = { close: vi.fn(), postMessage: vi.fn(), closed: false, focus: vi.fn() };
		s.windows.set(1, win as unknown as Window);
		s.popouts = [1];
		c.emit('disconnected', 'Relay connection closed (WebSocket 1006)', { closeCode: 1006 });
		expect(win.close).toHaveBeenCalled();
		expect(s.popouts).toEqual([]);
		expect(s.windows.size).toBe(0);
	});
});

describe('the clipboard of the active session', () => {
	const paste = (text: string) =>
		({
			getData: (t: string) => (t === 'text/plain' ? text : ''),
			items: [],
			files: []
		}) as unknown as DataTransfer;

	function live() {
		const t = setup();
		t.c.emit('state', 'streaming');
		return t;
	}

	test('the same paste reaches a second tab, a reconnected client and a new tab after closing the last', async () => {
		const { v } = live();
		await v.clipboard.fromPaste(paste('hello'));
		v.open('900100099');
		const other = v.active!;
		v.attach(other, document.createElement('canvas'));
		for (const reconnect of [false, true]) {
			if (reconnect) v.reconnect(other);
			const client = FakeClient.made.at(-1)!;
			client.emit('state', 'streaming');
			await v.clipboard.fromPaste(paste('hello'));
			expect(client.sendClipboard).toHaveBeenCalledWith({ text: 'hello' });
		}
		v.closeAll();
		v.open('900100088');
		const reopened = v.active!;
		v.attach(reopened, document.createElement('canvas'));
		const freshClient = FakeClient.made.at(-1)!;
		freshClient.emit('state', 'streaming');
		await v.clipboard.fromPaste(paste('hello'));
		expect(freshClient.sendClipboard).toHaveBeenCalledWith({ text: 'hello' });
	});

	test('a paste goes to the active session only while it streams with the clipboard on', async () => {
		const { v, s, c } = setup();
		expect(v.clipboardOff()).toBe('not_streaming');
		expect(await v.clipboard.fromPaste(paste('early'))).toBe('off');
		c.emit('state', 'streaming');
		expect(await v.clipboard.fromPaste(paste('hello'))).toBe('sent');
		expect(c.sendClipboard).toHaveBeenCalledWith({ text: 'hello' });
		v.setToggle('disableClipboard', true);
		expect(v.clipboardOff()).toBe('toggle');
		expect(await v.clipboard.fromPaste(paste('blocked'))).toBe('off');
		v.setToggle('disableClipboard', false);
		c.emit('permission', { permission: 2, enabled: false });
		expect(v.clipboardOff()).toBe('device');
		c.emit('permission', { permission: 2, enabled: true });
		s.viewOnly = true;
		expect(v.clipboardOff()).toBe('view_only');
		expect(c.sendClipboard).toHaveBeenCalledTimes(1);
	});

	test('what the device copies is written here for the active tab, not for a tab in the background', async () => {
		const writeText = vi.fn(async () => {});
		Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
		const a = live();
		a.c.emit('clipboard_remote', { text: 'from the device', pngBlob: null });
		await vi.runAllTimersAsync();
		expect(writeText).toHaveBeenCalledWith('from the device');
		a.v.open('900100099');
		const b = a.v.sessions[1]!;
		a.v.attach(b, document.createElement('canvas'));
		const other = FakeClient.made.at(-1)!;
		other.emit('state', 'streaming');
		a.c.emit('clipboard_remote', { text: 'from the background tab', pngBlob: null });
		await vi.runAllTimersAsync();
		expect(writeText).toHaveBeenCalledTimes(1);
		Reflect.deleteProperty(navigator, 'clipboard');
	});
});

describe('a device that is accepted by click', () => {
	test('waits on the accept step, keeps the remembered password and asks for no password', async () => {
		remembered.set('900100012', 'kept');
		const { s, c } = setup();
		c.emit('state', 'waiting_password');
		await vi.runAllTimersAsync();
		c.emit('state', 'authenticating');
		c.emit('approval_wait');
		expect(s.view).toBe('connecting');
		expect(s.stepId).toBe('accept');
		expect(s.loginError).toBe('');
		expect(remembered.get('900100012')).toBe('kept');
		remembered.clear();
	});
});

describe('touch input across reconnects', () => {
	test('reconnecting stops the old touch handler and binds a new one to the new renderer', () => {
		const instances: Array<{
			renderer: unknown;
			stop: ReturnType<typeof vi.fn>;
			start: ReturnType<typeof vi.fn>;
		}> = [];
		class FakeTouch {
			start = vi.fn();
			stop = vi.fn();
			setMode = vi.fn();
			constructor(
				public canvas: HTMLCanvasElement,
				public renderer: unknown
			) {
				instances.push(this);
			}
		}
		const prevMaxTouch = Object.getOwnPropertyDescriptor(navigator, 'maxTouchPoints');
		const prevWidth = window.innerWidth;
		Object.defineProperty(navigator, 'maxTouchPoints', { value: 5, configurable: true });
		Object.defineProperty(window, 'innerWidth', { value: 1024, configurable: true });
		touchHook.ctor = FakeTouch as unknown as new (...args: unknown[]) => unknown;
		try {
			const { v, s, c } = setup();
			c.emit('state', 'streaming');
			expect(instances).toHaveLength(1);
			expect(instances[0]!.renderer).toBe(c.renderer);

			v.reconnect(s);
			const nextClient = FakeClient.made.at(-1)!;
			nextClient.emit('state', 'streaming');

			expect(instances[0]!.stop).toHaveBeenCalled();
			expect(instances).toHaveLength(2);
			expect(instances[1]!.renderer).toBe(nextClient.renderer);
			expect(instances[1]!.start).toHaveBeenCalled();
		} finally {
			touchHook.ctor = null;
			if (prevMaxTouch) Object.defineProperty(navigator, 'maxTouchPoints', prevMaxTouch);
			else Reflect.deleteProperty(navigator, 'maxTouchPoints');
			Object.defineProperty(window, 'innerWidth', { value: prevWidth, configurable: true });
		}
	});
});

describe('opening files on connect', () => {
	test('closing a connecting session opened with filesOnConnect does not open files on the next session', async () => {
		const sheet = { open: vi.fn(), close: vi.fn(), isOpen: () => false, _session: null };
		fileSheetHook.sheet = sheet;
		try {
			const v = new Viewer({ data: data(), onleave: vi.fn() });
			v.open('900100012', 'first', 'Ubuntu 24.04', { filesOnConnect: true });
			const first = v.sessions[0]!;
			v.attach(first, document.createElement('canvas'));
			v.close('900100012', { suppressLeave: true });

			v.open('900100099', 'second', 'Ubuntu 24.04');
			const second = v.sessions[0]!;
			v.attach(second, document.createElement('canvas'));
			const secondClient = FakeClient.made.at(-1)!;
			(secondClient as unknown as { fileTransfer: object }).fileTransfer = {};
			secondClient.emit('session_start');
			await vi.runAllTimersAsync();

			expect(sheet.open).not.toHaveBeenCalled();
			expect(v.sheet).toBeNull();
		} finally {
			fileSheetHook.sheet = null;
		}
	});

	test('filesOnConnect stays bound to its own session across concurrent opens and failures', async () => {
		const sheet = { open: vi.fn(), close: vi.fn(), isOpen: () => false, _session: null };
		fileSheetHook.sheet = sheet;
		try {
			const v = new Viewer({ data: data(), onleave: vi.fn() });
			v.open('900100012', 'first', 'Ubuntu 24.04', { filesOnConnect: true });
			const first = v.sessions[0]!;
			v.attach(first, document.createElement('canvas'));
			const firstClient = FakeClient.made.at(-1)!;
			(firstClient as unknown as { fileTransfer: object }).fileTransfer = {};

			// Opening another session without filesOnConnect neither opens files for it nor clears first's flag
			v.open('900100099', 'second', 'Ubuntu 24.04');
			const second = v.sessions[1]!;
			v.attach(second, document.createElement('canvas'));
			const secondClient = FakeClient.made.at(-1)!;
			(secondClient as unknown as { fileTransfer: object }).fileTransfer = {};

			secondClient.emit('session_start');
			await vi.runAllTimersAsync();
			expect(sheet.open).not.toHaveBeenCalled();

			// Switching back to first while it connects still opens its file sheet on connect
			v.switchTo('900100012');
			firstClient.emit('session_start');
			await vi.runAllTimersAsync();
			expect(sheet.open).toHaveBeenCalledOnce();
		} finally {
			fileSheetHook.sheet = null;
		}
	});
});
