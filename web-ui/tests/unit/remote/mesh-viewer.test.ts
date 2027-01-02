/**
 * The mesh desktop viewer (src/lib/remote/client/neoviewer.ts, MNG_KVM
 * over the mesh relay, wrapped by mesh-adapter.ts) fed by a fake agent: binary
 * messages go straight into its stream parser, and the remote viewer runs
 * the real mesh client over a fake relay socket. No relay or agent runs.
 */
import { tick } from 'svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { NeoViewer } from '../../../src/lib/remote/client/neoviewer.ts';
import { FileTransferModal } from '../../../src/lib/remote/client/file-modal.ts';
import { MeshFileTransfer } from '../../../src/lib/remote/client/mesh-files.ts';
import { MeshSession, type MeshSessionOptions } from '../../../src/lib/remote/client/mesh-adapter.ts';
import { toast } from '#lib/ui/toasts.svelte.ts';
import { session } from './file-sheet-session.ts';

const g = { NeoViewer, MeshSession };

// The recording rule asks the server; here nothing must be recorded
vi.mock('../../../src/lib/remote/recording/provider.ts', () => ({
	prepare: vi.fn(async () => {}),
	takePrepared: vi.fn(() => null),
	ruleOf: vi.fn(async () => ({ may_record: true, must_record: false, mode: 'on_request' })),
	unavailable: (err: unknown) => err
}));

vi.mock('../../../src/lib/remote/viewer-client.ts', async () => {
	const mesh = await import('../../../src/lib/remote/client/mesh-adapter.ts');
	return {
		createClient: (canvas: HTMLCanvasElement, opts: MeshSessionOptions) => new mesh.MeshSession(canvas, opts),
		fileSheet: () => null,
		touchInput: () => null,
		videoDecodingSupported: () => true
	};
});
vi.mock('../../../src/lib/api/devices.ts', () => ({ getDevice: vi.fn(async () => ({})) }));
vi.mock('../../../src/lib/api/remote.ts', () => ({
	acceptCertificate: vi.fn(),
	getBillingCheck: vi.fn(async () => null),
	getPendingBillingSession: vi.fn(async () => null),
	submitWorkReport: vi.fn()
}));

beforeEach(() => {
	vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null);
});
afterEach(() => {
	vi.useRealTimers();
	vi.unstubAllGlobals();
});

/** A viewer whose relay said ready, with no socket */
function viewer() {
	vi.useFakeTimers();
	const v = new g.NeoViewer(document.createElement('canvas'), {});
	v._relayReady = true;
	v._state = 3;
	return v;
}

/** CMD_SCREEN: the agent's screen size */
function screenPacket(w: number, h: number) {
	return new Uint8Array([0, 7, 0, 8, w >> 8, w & 0xff, h >> 8, h & 0xff]);
}

function concat(...parts: Uint8Array[]) {
	const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
	let o = 0;
	for (const p of parts) {
		out.set(p, o);
		o += p.length;
	}
	return out;
}

describe('mesh pointer', () => {
	// A 1000x500 screen in a 1000x1000 box: fit leaves 250 above and below
	test.each([
		['fit', 500, 500, 500, 250],
		['fit', 500, 250, 500, 0],
		['fit', 500, 100, 500, 0],
		['fill', 500, 500, 500, 250],
		['fill', 0, 0, 250, 0],
		['1:1', 0, 250, 0, 0],
		['stretch', 500, 100, 500, 50]
	])('%s: a click at %i,%i lands on the pixel shown there', (mode, clientX, clientY, x, y) => {
		const v = viewer();
		v.canvas.width = 1000;
		v.canvas.height = 500;
		v.canvas.getBoundingClientRect = () => new DOMRect(0, 0, 1000, 1000);
		v.setScaleMode(mode);
		expect(v._canvasCoords(new MouseEvent('mousedown', { clientX, clientY }))).toEqual({ x, y });
	});
});

describe('mesh stream parser', () => {
	test('skips junk in one pass and still reads the packet after it', () => {
		const v = viewer();
		const slice = vi.spyOn(Uint8Array.prototype, 'slice');
		const junk = new Uint8Array(48 * 1024).fill(0xff);
		v._onBinary(concat(junk, screenPacket(1280, 720)).buffer);
		expect(v.canvas.width).toBe(1280);
		expect(v.canvas.height).toBe(720);
		// The old parser copied the rest of the buffer once per junk byte
		expect(slice.mock.calls.length).toBeLessThan(10);
	});

	test('a packet split over two messages is read once both halves are in', () => {
		const v = viewer();
		const p = screenPacket(800, 600);
		v._onBinary(p.slice(0, 5).buffer);
		expect(v.canvas.width).not.toBe(800);
		v._onBinary(p.slice(5).buffer);
		expect(v.canvas.width).toBe(800);
	});

	test('a tile too long for a 16-bit size is drawn, and the packet after it is read', () => {
		const v = viewer();
		const draw = vi.spyOn(v, '_drawTile').mockImplementation(() => {});
		const jpeg = new Uint8Array(70_000).fill(0x5a);
		const size = jpeg.length + 8;
		const jumbo = new Uint8Array([
			0,
			27,
			0,
			8,
			size >>> 24,
			(size >> 16) & 0xff,
			(size >> 8) & 0xff,
			size & 0xff
		]);
		const stream = concat(jumbo, new Uint8Array([0, 3, 0, 0, 1, 0, 0, 32]), jpeg, screenPacket(1280, 720));
		// In messages of 64 KB, as a pipe hands them over
		v._onBinary(stream.slice(0, 65_536).buffer);
		expect(draw).not.toHaveBeenCalled();
		v._onBinary(stream.slice(65_536).buffer);
		expect(draw).toHaveBeenCalledExactlyOnceWith(jpeg, 256, 32);
		expect(v.canvas.width).toBe(1280);
	});

	/** Tiles whose pictures decode when the test says so; the ones drawn, by x */
	function tiles(v: ReturnType<typeof viewer>) {
		const decode: { ok: () => void; bad: () => void }[] = [];
		const drawn: number[] = [];
		vi.stubGlobal(
			'createImageBitmap',
			() =>
				new Promise((resolve, reject) => {
					decode.push({ ok: () => resolve({}), bad: () => reject(new Error('no picture')) });
				})
		);
		v.ctx = { drawImage: (_: unknown, x: number) => drawn.push(x) } as unknown as CanvasRenderingContext2D;
		const send = (x: number) => v._onBinary(new Uint8Array([0, 3, 0, 9, 0, x, 0, 0, 1]).buffer);
		return { decode, drawn, send, settle: () => vi.advanceTimersByTimeAsync(0) };
	}

	test('the screen size sent again keeps the picture and the tiles after it', async () => {
		const v = viewer();
		const { decode, drawn, send, settle } = tiles(v);
		v._onBinary(screenPacket(1280, 720).buffer);
		send(1);
		const cleared = vi.spyOn(v.canvas, 'width', 'set');
		v._onBinary(screenPacket(1280, 720).buffer);
		send(2);
		for (const d of decode) d.ok();
		await settle();
		expect(cleared).not.toHaveBeenCalled();
		expect(drawn).toEqual([1, 2]);
	});

	test('a new screen size drops the tiles of the old one', async () => {
		const v = viewer();
		const { decode, drawn, send, settle } = tiles(v);
		v._onBinary(screenPacket(1280, 720).buffer);
		send(1);
		v._onBinary(screenPacket(1920, 1080).buffer);
		send(2);
		for (const d of decode) d.ok();
		await settle();
		expect(drawn).toEqual([2]);
	});

	test('a tile that is no picture does not hold up the ones after it', async () => {
		const v = viewer();
		const { decode, drawn, send, settle } = tiles(v);
		v._onBinary(screenPacket(1280, 720).buffer);
		send(1);
		send(2);
		decode[0]?.bad();
		decode[1]?.ok();
		await settle();
		expect(drawn).toEqual([2]);
	});

	test('gives up on a stream that is mostly junk, without freezing the tab', () => {
		const v = viewer();
		const ended: unknown[] = [];
		v.on('disconnected', (reason: unknown) => ended.push(reason));
		v._onBinary(new Uint8Array(1 << 20).fill(0xff).buffer);
		expect(ended).toHaveLength(1);
		expect(String(ended[0])).toMatch(/not a desktop stream/);
		expect(v._accum.length).toBe(0);
	});
});

describe('mesh file transfer list', () => {
	const f = { MeshFileTransfer, FileTransferModal };
	const planted = '"><meta http-equiv="refresh" content="0;url=https://evil.example">';

	test('an agent error names our own transfer, never an id the agent made up', () => {
		const events: [string, Record<string, unknown>][] = [];
		const ft = new f.MeshFileTransfer('900100012', (ev: string, data: unknown) =>
			events.push([ev, data as Record<string, unknown>])
		);
		ft._transfers.set(7, {
			id: 7,
			type: 'download',
			reqid: 3,
			status: 'transferring',
			chunks: [],
			path: '/x',
			fileName: 'x',
			fileSize: 0,
			receivedBytes: 0
		});
		ft._active = 7;
		ft._onJson(JSON.stringify({ action: 'downloaderror', reqid: planted }));
		expect(events).toEqual([]);
		ft._onJson(JSON.stringify({ action: 'downloaderror', reqid: 3 }));
		expect(events).toEqual([['file_transfer_error', { id: 7, error: undefined }]]);
		expect(ft._transfers.has(7)).toBe(false);
	});

	test('a transfer row puts its id into the page as text', () => {
		const modal = new f.FileTransferModal();
		const host = document.createElement('div');
		host.innerHTML = modal._renderTransferRowHtml({
			// An id the page did not make: it must end up as text
			id: planted as unknown as number,
			fileName: 'report.pdf',
			type: 'download',
			phase: 'error',
			percent: 0,
			transferred: 0,
			total: 0,
			error: 'downloaderror',
			resumable: false,
			isFolder: false,
			currentFile: null
		});
		expect(host.querySelector('meta')).toBeNull();
		expect(host.querySelectorAll('.ft-transfer-row')).toHaveLength(1);
		expect(host.querySelector<HTMLElement>('.ft-transfer-row')?.dataset.id).toBe(planted);
	});
});

const { Viewer } = await import('../../../src/lib/remote/viewer.svelte.ts');
type ViewerData = ConstructorParameters<typeof Viewer>[0]['data'];

/** The mesh relay socket the client opens; the test plays the agent */
class FakeSocket {
	static made: FakeSocket[] = [];
	readyState = 1;
	binaryType = '';
	sent: unknown[] = [];
	listeners: ((ev: { data: unknown }) => void)[] = [];
	onerror: unknown = null;
	onclose: (() => void) | null = null;
	constructor(public url: string) {
		FakeSocket.made.push(this);
	}
	addEventListener(_type: string, fn: (ev: { data: unknown }) => void) {
		this.listeners.push(fn);
	}
	send(d: unknown) {
		this.sent.push(d);
	}
	close() {
		this.readyState = 3;
	}
	receive(data: unknown) {
		for (const fn of this.listeners) fn({ data });
	}
	keyPackets() {
		return this.sent.filter((d) => d instanceof Uint8Array && d[1] === 1);
	}
}

describe('remote viewer with a mesh session', () => {
	function meshViewer(answer: object = {}) {
		FakeSocket.made = [];
		vi.stubGlobal('WebSocket', FakeSocket);
		vi.stubGlobal(
			'fetch',
			vi.fn(async () => ({ ok: true, json: async () => ({ browser_url: '/ws/mesh/relay', ...answer }) }))
		);
		const d = {
			success: true,
			device_id: 'mesh01',
			device: { name: 'office-pc', platform: 'Windows 11' },
			capabilities: { transport: 'mesh' },
			server_pub_key: '',
			connection: null,
			guest_token: '',
			mock_remote: null,
			user: { id: 1, name: 'demo_ui_admin' },
			csrf_token: 't'
		} as ViewerData;
		const v = new Viewer({ data: d, onleave: () => {} });
		const open = (id: string) => {
			v.open(id, id, 'Windows 11');
			const s = v.sessions.find((x) => x.deviceId === id)!;
			v.attach(s, document.createElement('canvas'));
			return s;
		};
		return { v, open };
	}
	// eslint-disable-next-line @typescript-eslint/no-explicit-any
	const desktopOf = (s: { client: unknown }) => (s.client as any)._desktop;

	test('a mesh session that starts takes keyboard and mouse input and counts frames', async () => {
		const { open } = meshViewer();
		const s = open('mesh01');
		await vi.waitFor(() => expect(FakeSocket.made).toHaveLength(1));
		FakeSocket.made[0]!.receive('c');
		expect(s.view).toBe('streaming');
		expect(desktopOf(s)._inputGrabbed).toBe(true);
		expect(desktopOf(s)._statsTimer).not.toBeNull();
		document.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', keyCode: 65 }));
		expect(FakeSocket.made[0]!.keyPackets()).toHaveLength(1);
	});

	test.each([
		['allowed', 'streaming'],
		['refused', 'failed'],
		['timeout', 'failed'],
		['nobody', 'failed']
	])('a session that asks the person first: %s', async (state, view) => {
		const { open } = meshViewer({ asks_person: true });
		const s = open('mesh01');
		await vi.waitFor(() => expect(FakeSocket.made).toHaveLength(1));
		const socket = FakeSocket.made[0]!;
		const say = (x: string) =>
			socket.receive(JSON.stringify({ ctrlChannel: '102938', type: 'ask', state: x }));
		socket.receive('c');
		say('waiting');
		expect(s.view).toBe('connecting');
		expect(s.awaitingConsent).toBe(true);
		say(state);
		if (view === 'failed') socket.onclose?.();
		expect(s.view).toBe(view);
		expect(s.awaitingConsent).toBe(false);
		if (view === 'failed') expect(s.statusText).toBe(`mesh.ask_${state}`);
	});

	test('a computer that cannot ask gets no session, and the viewer says what to do', async () => {
		const { open } = meshViewer();
		vi.stubGlobal(
			'fetch',
			vi.fn(async () => ({ ok: false, json: async () => ({ error: 'x', code: 'agent_cannot_ask' }) }))
		);
		const s = open('mesh01');
		await vi.waitFor(() => expect(s.view).toBe('failed'));
		expect(s.statusText).toBe('mesh.ask_cannot');
		expect(FakeSocket.made).toHaveLength(0);
	});

	test('a session the server stops recording says so and goes on', async () => {
		const { open } = meshViewer();
		const said = vi.spyOn(toast, 'error');
		const s = open('mesh01');
		await vi.waitFor(() => expect(FakeSocket.made).toHaveLength(1));
		FakeSocket.made[0]!.receive('cr');
		FakeSocket.made[0]!.receive('{"ctrlChannel":"102938","type":"other"}');
		expect(said).not.toHaveBeenCalled();
		FakeSocket.made[0]!.receive('{"ctrlChannel":"102938","type":"recording","state":"failed"}');
		expect(said).toHaveBeenCalledOnce();
		expect(s.view).toBe('streaming');
	});

	test('keys typed in a field of the page stay there, and a click on the picture sends them again', async () => {
		const { open } = meshViewer();
		const s = open('mesh01');
		await vi.waitFor(() => expect(FakeSocket.made).toHaveLength(1));
		const socket = FakeSocket.made[0]!;
		socket.receive('c');
		await tick();
		const canvas = desktopOf(s).canvas as HTMLCanvasElement;
		canvas.tabIndex = 0;
		const field = document.createElement('input');
		// jsdom has no layout: a field that shows has an offsetParent
		Object.defineProperty(field, 'offsetParent', { value: document.body });
		document.body.append(canvas, field);
		const key = (type: string, code = 65) => {
			const e = new KeyboardEvent(type, { key: 'a', keyCode: code, bubbles: true, cancelable: true });
			document.activeElement!.dispatchEvent(e);
			return e.defaultPrevented;
		};
		try {
			canvas.focus();
			key('keydown', 17);
			field.focus();
			expect(key('keydown')).toBe(false);
			expect(key('keyup')).toBe(false);
			// Only the key held on the device when the focus moved: down and up
			key('keyup', 17);
			expect(socket.keyPackets().map((p) => [...(p as Uint8Array)].slice(-2))).toEqual([
				[0, 17],
				[1, 17]
			]);
			canvas.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, cancelable: true }));
			expect(document.activeElement).toBe(canvas);
			expect(key('keydown')).toBe(true);
			expect(socket.keyPackets()).toHaveLength(3);
		} finally {
			canvas.remove();
			field.remove();
		}
	});

	test.each([
		['the window loses the focus', () => window.dispatchEvent(new Event('blur'))],
		['another tab is opened', (nv: NeoViewer) => nv.setActive(false)],
		['the session goes to view only', (nv: NeoViewer) => nv.setViewOnly(true)],
		['the session ends', (nv: NeoViewer) => nv.disconnect()]
	])('a held key and mouse button are let go on the device when %s', (_when, leave) => {
		const nv = new g.NeoViewer(document.createElement('canvas'), {});
		nv.canvas.width = nv.canvas.height = 100;
		nv.canvas.getBoundingClientRect = () => new DOMRect(0, 0, 100, 100);
		nv._onRelayReady();
		const send = vi.spyOn(nv, '_sendRaw').mockImplementation(() => {});
		document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Alt', keyCode: 18 }));
		nv.canvas.dispatchEvent(new MouseEvent('mousedown', { clientX: 7, clientY: 9 }));
		send.mockClear();
		leave(nv);
		expect(send.mock.calls.map(([packet]) => [...packet])).toEqual([
			[0, 1, 0, 6, 1, 18],
			[0, 2, 0, 10, 0, 4, 0, 7, 0, 9]
		]);
		nv.disconnect();
		expect(send).toHaveBeenCalledTimes(2);
	});

	test('a mouse button let go outside the picture is let go on the device', () => {
		const nv = new g.NeoViewer(document.createElement('canvas'), {});
		nv.canvas.width = nv.canvas.height = 100;
		nv.canvas.getBoundingClientRect = () => new DOMRect(0, 0, 100, 100);
		nv._onRelayReady();
		const mouse = vi.spyOn(nv, '_sendMouse');
		// A click on the page beside the picture is none on the device
		document.body.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }));
		expect(mouse).not.toHaveBeenCalled();
		nv.canvas.dispatchEvent(new MouseEvent('mousedown', { clientX: 50, clientY: 50 }));
		document.body.dispatchEvent(new MouseEvent('mouseup', { bubbles: true, clientX: 300, clientY: 50 }));
		expect(mouse).toHaveBeenLastCalledWith(2, 99, 50, 4);
		nv.disconnect();
	});

	test('keys go only to the active tab, and closing a tab removes its key listeners', async () => {
		const add = vi.spyOn(document, 'addEventListener');
		const remove = vi.spyOn(document, 'removeEventListener');
		const { v, open } = meshViewer();
		const first = open('mesh01');
		await vi.waitFor(() => expect(FakeSocket.made).toHaveLength(1));
		open('mesh02');
		await vi.waitFor(() => expect(FakeSocket.made).toHaveLength(2));
		// The first tab becomes ready in the background
		FakeSocket.made[0]!.receive('c');
		expect(first.view).toBe('streaming');
		document.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', keyCode: 65 }));
		expect(FakeSocket.made[0]!.keyPackets()).toHaveLength(0);

		v.switchTo('mesh01');
		document.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', keyCode: 65 }));
		expect(FakeSocket.made[0]!.keyPackets()).toHaveLength(1);

		const keyListeners = add.mock.calls.filter((c) => c[0] === 'keydown' || c[0] === 'keyup');
		expect(keyListeners.length).toBeGreaterThan(0);
		v.close('mesh01');
		for (const call of keyListeners) expect(remove).toHaveBeenCalledWith(...call);
	});

	test.each([
		['the operator ends it', (ms: InstanceType<typeof g.MeshSession>) => ms.disconnect()],
		['the relay closes the socket', () => FakeSocket.made[0]!.onclose?.()]
	])('a mesh session says once that it ended: %s', async (_how, end) => {
		FakeSocket.made = [];
		vi.stubGlobal('WebSocket', FakeSocket);
		vi.stubGlobal(
			'fetch',
			vi.fn(async () => ({ ok: true, json: async () => ({ browser_url: '/ws/mesh/relay' }) }))
		);
		const ms = new g.MeshSession(document.createElement('canvas'), { deviceId: 'mesh01' });
		const said: string[] = [];
		ms.on('state', (st: string) => said.push('state ' + st));
		ms.on('disconnected', () => said.push('disconnected'));
		await ms.connect();
		FakeSocket.made[0]!.receive('c');
		said.length = 0;
		end(ms);
		// The socket's own close event comes after
		FakeSocket.made[0]!.onclose?.();
		expect(said).toEqual(['state disconnected', 'disconnected']);
	});

	test('a mesh session cancelled while its tunnel is asked for opens no socket', async () => {
		FakeSocket.made = [];
		vi.stubGlobal('WebSocket', FakeSocket);
		let answer = (_r: unknown) => {};
		vi.stubGlobal(
			'fetch',
			vi.fn(() => new Promise((done) => (answer = done)))
		);
		const ms = new g.MeshSession(document.createElement('canvas'), { deviceId: 'mesh01' });
		const connecting = ms.connect();
		ms.disconnect();
		answer({ ok: true, json: async () => ({ browser_url: '/ws/mesh/relay', ...answer }) });
		await connecting;
		expect(FakeSocket.made).toHaveLength(0);
	});

	test('a listener that throws does not stop the mesh client or the desktop viewer', () => {
		const err = vi.spyOn(console, 'error').mockImplementation(() => {});
		const nv = new g.NeoViewer(document.createElement('canvas'), {});
		nv.on('session_start', () => {
			throw new Error('listener broke');
		});
		nv._onRelayReady();
		expect(nv._inputGrabbed).toBe(true);
		expect(nv._statsTimer).not.toBeNull();
		nv.disconnect();

		const ms = new g.MeshSession(document.createElement('canvas'), { deviceId: 'mesh01' });
		const after = vi.fn();
		ms.on('state', () => {
			throw new Error('listener broke');
		});
		ms.on('state', after);
		ms._emit('state', 'streaming');
		expect(after).toHaveBeenCalledWith('streaming');
		expect(err).toHaveBeenCalled();
	});
});

describe('mesh file transfer', () => {
	const f = { MeshFileTransfer };

	test('the files tunnel request carries the CSRF token', async () => {
		(window as unknown as { NeoDesk: Record<string, unknown> }).NeoDesk = { csrfToken: 'csrf-1' };
		const fetchMock = vi.fn(async () => ({ ok: false, json: async () => ({ error: 'stop here' }) }));
		vi.stubGlobal('fetch', fetchMock);
		const ft = new f.MeshFileTransfer('mesh01', () => {});
		await expect(ft._ensureConnected()).rejects.toThrow('stop here');
		const init = (fetchMock.mock.calls[0] as unknown as [string, RequestInit])[1];
		expect((init.headers as Record<string, string>)['X-CSRF-Token']).toBe('csrf-1');
	});

	test.each([
		['a folder is opened', (ft: MeshFileTransfer) => ft.browseDir('/tmp')],
		['a folder is made', (ft: MeshFileTransfer) => ft.createDir('/tmp/new')],
		['a file is deleted', (ft: MeshFileTransfer) => ft.removeFile('/tmp/a.txt')],
		['a folder is deleted', (ft: MeshFileTransfer) => ft.removeDir('/tmp/old', true)]
	])('the file sheet says why the device is not reached when %s', async (_what, act) => {
		vi.useFakeTimers();
		vi.stubGlobal(
			'fetch',
			vi.fn(async () => ({ ok: false, json: async () => ({ error: 'mesh agent not connected' }) }))
		);
		const events: [string, unknown][] = [];
		const ft = new f.MeshFileTransfer('mesh01', (ev: string, data: unknown) => events.push([ev, data]));
		ft.enable();
		act(ft);
		// Past the time a folder's list may take: that message must not replace this one
		await vi.advanceTimersByTimeAsync(10_000);
		expect(events.filter(([ev]) => ev !== 'file_browsing')).toEqual([
			['file_connect_error', { error: 'mesh agent not connected' }]
		]);
	});

	test('a change is done when the agent says so, and says why it was not made', async () => {
		const sent: Record<string, unknown>[] = [];
		const events: [string, unknown][] = [];
		const ft = new f.MeshFileTransfer('mesh01', (ev: string, data: unknown) => events.push([ev, data]));
		ft._ws = {
			readyState: WebSocket.OPEN,
			send: (d: string) => sent.push(JSON.parse(d))
		} as unknown as WebSocket;
		ft._relayReady = true;
		ft.enable();
		ft.createDir('/srv/new');
		// On Linux a backslash is part of the name
		ft.removeFile('/srv/a\\b');
		ft.removeDir('C:\\Users\\old', true);
		await vi.waitFor(() => expect(sent).toHaveLength(3));
		expect(sent).toMatchObject([
			{ action: 'mkdir', path: '/srv/new' },
			{ action: 'rm', path: '/srv', delfiles: ['a\\b'], rec: 0 },
			{ action: 'rm', path: 'C:\\Users', delfiles: ['old'], rec: 1 }
		]);
		expect(events).toEqual([]);
		ft._onJson(JSON.stringify({ action: 'mkdir', reqid: sent[0]!.reqid, error: 'exists' }));
		ft._onJson(JSON.stringify({ action: 'rm', reqid: sent[1]!.reqid }));
		ft._onJson(JSON.stringify({ action: 'rm', reqid: sent[2]!.reqid, error: 'access' }));
		expect(events).toEqual([
			['file_action', undefined],
			['file_action_error', { action: 'create_dir', path: '/srv/new', error: 'exists' }],
			['file_action', undefined],
			['file_action', undefined],
			['file_action_error', { action: 'remove_dir', path: 'C:\\Users\\old', error: 'access' }]
		]);
	});

	test('an upload sends each chunk once, in order, then says it is done', async () => {
		const sent: unknown[] = [];
		const events: [string, Record<string, unknown>][] = [];
		const ft = new f.MeshFileTransfer('mesh01', (ev: string, data: unknown) =>
			events.push([ev, data as Record<string, unknown>])
		);
		ft._ws = { readyState: WebSocket.OPEN, send: (d: unknown) => sent.push(d) } as unknown as WebSocket;
		ft._relayReady = true;
		ft.enable();
		const bytes = new Uint8Array(150 * 1024).map((_, i) => i % 251);
		const id = ft.uploadFile(new File([bytes], 'tool.bin'), '/tmp');
		const binary = () => sent.filter((d): d is Uint8Array => d instanceof Uint8Array);
		await vi.waitFor(() => expect(binary()).toHaveLength(1));
		const start = JSON.parse(sent[0] as string);
		expect(start).toMatchObject({ action: 'upload', path: '/tmp/tool.bin' });
		for (const n of [2, 3]) {
			ft._onJson(JSON.stringify({ action: 'uploadack', reqid: start.reqid }));
			await vi.waitFor(() => expect(binary()).toHaveLength(n));
		}
		ft._onJson(JSON.stringify({ action: 'uploadack', reqid: start.reqid }));
		// Done once the agent closed the file
		expect(events.some(([ev]) => ev === 'file_transfer_complete')).toBe(false);
		ft._onJson(JSON.stringify({ action: 'uploaddone', reqid: start.reqid }));
		const body = binary().map((c) => c.slice(1));
		expect(body.map((c) => c.length)).toEqual([65536, 65536, 150 * 1024 - 131072]);
		const joined = new Uint8Array(body.reduce((n, c) => n + c.length, 0));
		let o = 0;
		for (const c of body) {
			joined.set(c, o);
			o += c.length;
		}
		expect(joined).toEqual(bytes);
		expect(JSON.parse(sent.at(-1) as string)).toEqual({ action: 'uploaddone', reqid: start.reqid });
		expect(events.find(([ev]) => ev === 'file_transfer_complete')?.[1]).toEqual({ id, type: 'upload' });
	});
});

describe('mesh file download', () => {
	async function downloading() {
		const sent: { action: string; reqid: number; path?: string }[] = [];
		const events: [string, Record<string, unknown>][] = [];
		const ft = new MeshFileTransfer('mesh01', (ev: string, data: unknown) =>
			events.push([ev, data as Record<string, unknown>])
		);
		ft._ws = {
			readyState: WebSocket.OPEN,
			send: (d: unknown) => sent.push(JSON.parse(d as string))
		} as unknown as WebSocket;
		ft._relayReady = true;
		ft.enable();
		const saved: [string, number[]][] = [];
		ft._saveDownload = async (name: string, blob: Blob) => {
			saved.push([name, [...new Uint8Array(await blob.arrayBuffer())]]);
			return true;
		};
		const id = ft.downloadFile('/tmp', { name: 'a.bin', size: 8 });
		await vi.waitFor(() => expect(sent).toHaveLength(1));
		const agent = (action: string, reqid = sent[0]?.reqid) => ft._onJson(JSON.stringify({ action, reqid }));
		const named = (name: string) => events.filter(([ev]) => ev === name).map(([, data]) => data);
		return { ft, events, id, sent, saved, agent, named };
	}

	test('shows its progress in the file sheet while it runs', async () => {
		const d = await downloading();
		d.agent('downloadstart');
		d.ft._onBinary(new Uint8Array([0, 1, 2, 3, 4]));
		expect(d.named('file_transfer_progress')).toEqual([
			{ id: d.id, transferred: 4, fileSize: 8, percent: 50 }
		]);
		expect(d.sent.at(-1)).toEqual({ action: 'downloadack', reqid: d.sent[0]?.reqid });
	});

	test('keeps every byte, also a zero or a brace that starts a piece', async () => {
		const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
		const d = await downloading();
		d.agent('downloadstart');
		d.ft._onBinary(new Uint8Array([0, 0, 1]));
		d.ft._onBinary(new Uint8Array([0, 0x7b, 0x22]));
		// The size in the list can be old: the agent says when the file is over
		expect(d.saved).toEqual([]);
		d.agent('downloaddone');
		await vi.waitFor(() => expect(d.named('file_transfer_complete')).toHaveLength(1));
		expect(d.saved).toEqual([['a.bin', [0, 1, 0x7b, 0x22]]]);
		expect(click).not.toHaveBeenCalled();
	});

	test('the next one waits, and gets nothing of a cancelled one', async () => {
		const d = await downloading();
		d.agent('downloadstart');
		d.ft.downloadFile('/tmp', { name: 'b.bin', size: 1 });
		expect(d.sent.filter((m) => m.action === 'download')).toHaveLength(1);
		d.ft.cancelTransfer(d.id);
		await vi.waitFor(() => expect(d.sent.at(-1)).toMatchObject({ action: 'download', path: '/tmp/b.bin' }));
		expect(d.sent.at(-2)).toEqual({ action: 'downloadcancel', reqid: d.sent[0]?.reqid });
		const next = d.sent.at(-1)?.reqid;
		// Still on its way when the first one was cancelled
		d.ft._onBinary(new Uint8Array([0, 9]));
		d.agent('downloadstart', next);
		d.ft._onBinary(new Uint8Array([0, 5]));
		d.agent('downloaddone', next);
		await vi.waitFor(() => expect(d.saved).toEqual([['b.bin', [5]]]));
	});
});

test('the agent says what is a folder, not the name', () => {
	const dirs: { entries: { name: string; isDir: boolean }[] }[] = [];
	const ft = new MeshFileTransfer('mesh01', (_: string, data: unknown) =>
		dirs.push(data as (typeof dirs)[0])
	);
	const dir = [
		{ n: 'README', s: 0, t: 3, dt: 1 },
		{ n: '.config', s: 4096, t: 2, dt: 1 }
	];
	ft._onJson(JSON.stringify({ action: 'ls', path: '/home', dir }));
	expect(dirs[0]?.entries.map((e) => [e.name, e.isDir])).toEqual([
		['.config', true],
		['README', false]
	]);
});

test('a folder the agent cannot read is an error, not an empty folder', () => {
	const events: [string, unknown][] = [];
	const ft = new MeshFileTransfer('mesh01', (event: string, data: unknown) => events.push([event, data]));
	ft._onJson(JSON.stringify({ action: 'ls', path: '/home', dir: [{ n: 'notes', s: 1, t: 3, dt: 1 }] }));
	ft._onJson(JSON.stringify({ action: 'ls', path: '/root', dir: [], error: 'Error: no access' }));
	expect(events.at(-1)).toEqual(['file_browse_error', { path: '/root', error: 'Error: no access' }]);
	expect(ft.currentPath).toBe('/home');
});

describe('file sheet: a second factor for the file transfer session', () => {
	const f = { FileTransferModal };

	test('asks for the code inside the sheet and sends it to the file transfer session', () => {
		const { client, emit } = session('900100012');
		const submitFile2FA = vi.fn();
		const modal = new f.FileTransferModal();
		modal.open({ deviceId: '900100012', client: { ...client, submitFile2FA } });
		emit('file_2fa_required');
		const list = modal._el?.querySelector('.ft-remote-list') as HTMLElement;
		const input = list.querySelector('input') as HTMLInputElement;
		expect(input).not.toBeNull();
		input.value = '123 456';
		(list.querySelector('form') as HTMLFormElement).requestSubmit();
		expect(submitFile2FA).toHaveBeenCalledWith('123456');

		emit('file_2fa_error', 'Wrong 2FA Code');
		expect(list.textContent).toContain('Wrong 2FA Code');
		expect(list.querySelector('input')).not.toBeNull();
		modal.close();
	});
});
