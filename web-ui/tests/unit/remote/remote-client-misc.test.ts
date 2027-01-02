/**
 * Smaller parts of the wrapped remote client (src/lib/remote/client): the CDAP
 * download's save hook, the Linux key codes of Map mode, cancelling a
 * RustDesk connect, and the CDAP session chat. Sockets are fakes.
 */
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { CDAPFileTransfer } from '../../../src/lib/remote/client/cdap-filetransfer.ts';
import { CDAPSession } from '../../../src/lib/remote/client/cdap-adapter.ts';
import { RDSession } from '../../../src/lib/remote/client/client.ts';
import { RDKeyboardScancode } from '../../../src/lib/remote/client/keyboard-scancode.ts';

const g = { RDSession, RDKeyboardScancode, CDAPFileTransfer, CDAPSession };

/** A socket that stays connecting until the test opens it */
class FakeSocket {
	static CONNECTING = 0;
	static OPEN = 1;
	static CLOSED = 3;
	static made: FakeSocket[] = [];
	readyState = 0;
	binaryType = '';
	sent: unknown[] = [];
	closed = false;
	listeners = new Map<string, ((ev: unknown) => void)[]>();
	onopen: (() => void) | null = null;
	onerror: ((e: unknown) => void) | null = null;
	onclose: ((e: unknown) => void) | null = null;
	onmessage: ((e: { data: unknown }) => void) | null = null;
	constructor(public url: string) {
		FakeSocket.made.push(this);
	}
	addEventListener(type: string, fn: (ev: unknown) => void) {
		this.listeners.set(type, [...(this.listeners.get(type) ?? []), fn]);
	}
	send(d: unknown) {
		this.sent.push(d);
	}
	close() {
		this.closed = true;
		this.readyState = 3;
	}
	open() {
		this.readyState = 1;
		this.onopen?.();
		for (const fn of this.listeners.get('open') ?? []) fn({});
	}
	message(data: unknown) {
		this.onmessage?.({ data });
		for (const fn of this.listeners.get('message') ?? []) fn({ data });
	}
	/** The close event, which comes later than close() */
	ended(reason = '') {
		this.readyState = 3;
		this.onclose?.({ reason });
		for (const fn of this.listeners.get('close') ?? []) fn({ reason });
	}
}

beforeEach(() => {
	vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null);
	FakeSocket.made = [];
	vi.stubGlobal('WebSocket', FakeSocket);
});
afterEach(() => vi.unstubAllGlobals());

describe('CDAP file download', () => {
	test('hands the save hook the file name, then the file', async () => {
		const events: string[] = [];
		const ft = new g.CDAPFileTransfer({ deviceId: 'cdap-1', emit: (ev: string) => events.push(ev) });
		ft._ws = { readyState: FakeSocket.OPEN, send: () => {} } as unknown as WebSocket;
		const save = vi.fn();
		ft._saveDownload = save;
		ft.downloadFile('/docs', { name: 'report.txt', size: 3 });
		await vi.waitFor(() => expect(Object.keys(ft._pending)).toHaveLength(1));
		ft._pending[Object.keys(ft._pending)[0]!]?.({ data: btoa('abc') });
		expect(save).toHaveBeenCalledOnce();
		const [name, blob] = save.mock.calls[0]!;
		expect(name).toBe('report.txt');
		expect(await (blob as Blob).text()).toBe('abc');
		expect(events).toEqual(['file_transfer_start', 'file_transfer_progress', 'file_transfer_complete']);
	});
});

describe('CDAP file transfer socket', () => {
	function transfer() {
		const events: [string, Record<string, unknown>][] = [];
		const ft = new g.CDAPFileTransfer({
			deviceId: 'cdap-1',
			emit: (ev: string, data?: unknown) => events.push([ev, (data ?? {}) as Record<string, unknown>])
		});
		const errorsOf = (id: number) => events.filter(([ev, d]) => ev === 'file_transfer_error' && d.id === id);
		return { ft, events, errorsOf };
	}

	test('a download whose socket fails says so', async () => {
		const t = transfer();
		const id = t.ft.downloadFile('/docs', { name: 'report.txt', size: 3 });
		await vi.waitFor(() => expect(FakeSocket.made).toHaveLength(1));
		FakeSocket.made[0]!.onerror?.({});
		FakeSocket.made[0]!.onclose?.({});
		await vi.waitFor(() => expect(t.errorsOf(id)).toHaveLength(1));
	});

	test('a socket the browser refused to make is tried again on the next transfer', async () => {
		const t = transfer();
		const Real = FakeSocket;
		let refuse = true;
		vi.stubGlobal(
			'WebSocket',
			Object.assign(
				function (url: string) {
					if (refuse) throw new Error('blocked');
					return new Real(url);
				},
				{ CONNECTING: 0, OPEN: 1, CLOSED: 3 }
			)
		);
		const first = t.ft.downloadFile('/docs', { name: 'a.txt', size: 1 });
		await vi.waitFor(() => expect(t.errorsOf(first)).toHaveLength(1));
		refuse = false;
		t.ft.downloadFile('/docs', { name: 'b.txt', size: 1 });
		await vi.waitFor(() => expect(FakeSocket.made).toHaveLength(1));
	});
});

describe('CDAP transfers that wait for the device', () => {
	/** An upload that was sent; `answers` are the transfer events the sheet gets for it */
	async function upload() {
		const events: [string, Record<string, unknown>][] = [];
		const ft = new g.CDAPFileTransfer({
			deviceId: 'cdap-1',
			emit: (ev: string, data?: unknown) => events.push([ev, (data ?? {}) as Record<string, unknown>])
		});
		const id = ft.uploadFile(new File(['abc'], 'a.txt'), '/etc');
		const ws = FakeSocket.made[0]!;
		ws.open();
		await vi.waitFor(() => expect(ws.sent).toHaveLength(1));
		const sent = JSON.parse(String(ws.sent[0])) as { type: string; data: Record<string, unknown> };
		const answers = () =>
			events.filter(([ev]) => /_(complete|error)$/.test(ev)).map(([ev, d]) => [ev, d.id, d.error]);
		expect(answers()).toEqual([]);
		return { ft, ws, id, sent, answers };
	}

	test('an upload is done when the device wrote the file', async () => {
		const { ws, id, sent, answers } = await upload();
		expect(sent).toMatchObject({ type: 'file_write', data: { path: '/etc/a.txt', data: btoa('abc') } });
		ws.message(JSON.stringify({ type: 'file_write_response', request_id: sent.data.request_id }));
		expect(answers()).toEqual([['file_transfer_complete', id, undefined]]);
	});

	test('an upload the device refuses fails with its reason, also without the request id', async () => {
		const { ws, id, answers } = await upload();
		ws.message(JSON.stringify({ type: 'file_write_response', error: 'read-only' }));
		expect(answers()).toEqual([['file_transfer_error', id, 'read-only']]);
	});

	test('an upload and a download fail when the connection drops', async () => {
		const { ft, ws, id, answers } = await upload();
		const download = ft.downloadFile('/etc', { name: 'b.txt' });
		await vi.waitFor(() => expect(ws.sent).toHaveLength(2));
		ws.ended();
		const closed = 'File transfer connection closed';
		expect(answers()).toEqual([
			['file_transfer_error', id, closed],
			['file_transfer_error', download, closed]
		]);
	});
});

describe('the end of a CDAP session', () => {
	function streaming() {
		const s = new g.CDAPSession(document.createElement('canvas'), { deviceId: 'cdap-1' });
		const ends: unknown[] = [];
		s.on('disconnected', (reason: unknown) => ends.push(reason));
		void s.connect();
		const desktops = () => FakeSocket.made.filter((w) => w.url.endsWith('/desktop'));
		const ws = desktops()[0]!;
		ws.open();
		ws.message(JSON.stringify({ type: 'ready', session_id: 's1' }));
		return { s, ends, desktops, ws };
	}

	test('is said once, by the end message, the close or Disconnect', () => {
		const { s, ends, ws } = streaming();
		ws.message(JSON.stringify({ type: 'end', reason: 'agent_shutdown' }));
		ws.ended('agent_shutdown');
		s.disconnect();
		expect(ends).toEqual(['agent_shutdown']);
	});

	test('does not come when the session changes the video format: it connects again once the socket closed', () => {
		const { s, ends, desktops, ws } = streaming();
		s._handleCodecFailed('av1');
		expect(desktops()).toHaveLength(1);
		ws.ended('codec_fallback');
		expect(desktops()).toHaveLength(2);
		expect(s.state).toBe('connecting');
		expect(ends).toEqual([]);
		s.disconnect();
		desktops()[1]!.ended();
		expect(desktops()).toHaveLength(2);
		expect(ends).toEqual(['user']);
	});
});

describe('Map keyboard mode on Linux peers', () => {
	test('Delete, Pause and the arrows send their own X11 key codes', () => {
		const code = (c: string) => g.RDKeyboardScancode.codeToScancode(c, 'Linux');
		expect(code('Delete')).toBe(119);
		expect(code('Pause')).toBe(127);
		expect(code('ArrowUp')).toBe(111);
		const values = Object.values(g.RDKeyboardScancode.CODE_TO_LINUX_SCAN) as number[];
		expect(new Set(values).size).toBe(values.length);
	});
});

describe('Map keyboard mode on a Mac', () => {
	test('keys send the Mac key codes, also the A key with its code 0', () => {
		const code = (c: string) => g.RDKeyboardScancode.codeToScancode(c, 'Mac OS');
		expect(['KeyA', 'KeyS', 'Enter', 'ShiftLeft', 'MetaLeft', 'ArrowUp', 'Delete'].map(code)).toEqual([
			0, 1, 36, 56, 55, 126, 117
		]);
		const values = Object.values(g.RDKeyboardScancode.CODE_TO_MAC_KEYCODE);
		expect(new Set(values).size).toBe(values.length);
	});
});

describe('cancelling a RustDesk connect', () => {
	test('Cancel while the rendezvous socket opens closes it, and nothing goes to the device afterwards', async () => {
		const c = new g.RDSession(document.createElement('canvas'), { deviceId: '900100012', serverPubKey: '' });
		const errors: unknown[] = [];
		c.on('error', (m: unknown) => errors.push(m));
		const connecting = c.connect();
		await vi.waitFor(() => expect(FakeSocket.made).toHaveLength(1));
		const rendezvous = FakeSocket.made[0]!;
		c.disconnect();
		expect(rendezvous.closed).toBe(true);
		// The socket opens late anyway
		rendezvous.open();
		await connecting;
		expect(rendezvous.sent).toEqual([]);
		expect(FakeSocket.made).toHaveLength(1);
		expect(errors).toEqual([]);
		expect(c.state).toBe('disconnected');
	});
});

describe('CDAP session chat', () => {
	test("the operator's own messages, echoed by the relay, do not come back as received", () => {
		const s = new g.CDAPSession(document.createElement('canvas'), { deviceId: 'cdap-1' });
		const received: unknown[] = [];
		s.on('chat', (t: unknown) => received.push(t));
		s._connectChat();
		const ws = FakeSocket.made[0]!;
		ws.message(JSON.stringify({ type: 'message', text: 'on my way', from: 'operator' }));
		ws.message(JSON.stringify({ type: 'message', text: 'thanks', from: 'cdap-1' }));
		expect(received).toEqual(['thanks']);
	});
});
