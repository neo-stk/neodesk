import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { GuacamoleDisplay } from '../../../src/lib/remote/client/guac-display.ts';
import { charKeysym, eventKeysym, rdpLayout } from '../../../src/lib/remote/client/guac-keysym.ts';
import {
	GuacamoleParser,
	blobBytes,
	encodeInstruction
} from '../../../src/lib/remote/client/guac-protocol.ts';
import { RemoteTargetSession } from '../../../src/lib/remote/client/remote-target.ts';

/** The names guacd 1.5.5 asks an RDP session for, shortened to the ones that matter here */
const RDP_ARGS = [
	'VERSION_1_5_0',
	'hostname',
	'port',
	'username',
	'password',
	'width',
	'height',
	'resize-method',
	'ignore-cert'
];

class Gateway {
	static OPEN = 1;
	static CLOSING = 2;
	static last: Gateway;
	readyState = 1;
	binaryType = '';
	sent: string[][] = [];
	onopen: (() => void) | null = null;
	onmessage: ((e: { data: string }) => void) | null = null;
	onerror: (() => void) | null = null;
	onclose: (() => void) | null = null;
	private parser = new GuacamoleParser();
	constructor() {
		Gateway.last = this;
	}
	send(text: string) {
		this.sent.push(...this.parser.feed(text));
	}
	close() {
		this.readyState = 3;
	}
	/** guacd's side of the dialogue */
	says(...instructions: string[][]) {
		this.onmessage?.({ data: instructions.map(encodeInstruction).join('') });
	}
	take(): string[][] {
		return this.sent.splice(0);
	}
}

let drawn: unknown[][];

/** jsdom draws nothing: a context that writes down what it is asked for */
function context(canvas: HTMLCanvasElement) {
	return {
		canvas,
		globalCompositeOperation: 'source-over',
		globalAlpha: 1,
		fillStyle: '',
		save() {},
		restore() {},
		beginPath() {},
		rect() {},
		clip() {},
		clearRect() {},
		setTransform() {},
		fillRect(...args: number[]) {
			drawn.push(['fill', this.fillStyle, ...args]);
		},
		drawImage(image: { name?: string }, ...args: number[]) {
			if (image.name) drawn.push([image.name, this.globalCompositeOperation, ...args]);
		}
	};
}

beforeEach(() => {
	drawn = [];
	const contexts = new WeakMap<HTMLCanvasElement, unknown>();
	vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockImplementation(function (this: HTMLCanvasElement) {
		if (!contexts.has(this)) contexts.set(this, context(this));
		return contexts.get(this) as never;
	});
	vi.stubGlobal('WebSocket', Gateway);
	vi.stubGlobal('createImageBitmap', async (blob: Blob) => ({
		name: await blob.text(),
		width: 20,
		height: 10,
		close() {}
	}));
});
afterEach(() => {
	vi.unstubAllGlobals();
	vi.restoreAllMocks();
});

async function session() {
	const canvas = document.createElement('canvas');
	[canvas.width, canvas.height] = [800, 600];
	const s = new RemoteTargetSession(canvas, { deviceId: 'rt_1' });
	const events: unknown[][] = [];
	for (const name of [
		'session_start',
		'error',
		'login_error',
		'certificate_required',
		'clipboard_remote',
		'password_required'
	])
		s.on(name, (...args: unknown[]) => events.push([name, ...args]));
	await s.authenticate('pw');
	const guacd = Gateway.last;
	guacd.onopen?.();
	return { s, canvas, guacd, events };
}

async function running() {
	const all = await session();
	all.guacd.says(['ready', '$1'], ['size', '0', '800', '600'], ['sync', '1']);
	await vi.waitFor(() => expect(all.s.state).toBe('streaming'));
	all.guacd.take();
	return all;
}

describe('an RDP or VNC session with guacd', () => {
	test('names size, sound, video and images before it connects', async () => {
		const { guacd } = await session();
		expect(guacd.take()).toEqual([['select', 'rdp']]);
		guacd.says(['args', ...RDP_ARGS]);
		const sent = guacd.take();
		expect(sent.map(([opcode]) => opcode)).toEqual([
			'size',
			'audio',
			'video',
			'image',
			'timezone',
			'connect'
		]);
		expect(sent.at(-1)).toEqual([
			'connect',
			'VERSION_1_5_0',
			'',
			'',
			'',
			'pw',
			'1024',
			'768',
			'display-update',
			''
		]);
	});

	test('draws an image on its layer at its place and starts with the first frame', async () => {
		const { s, guacd, events } = await session();
		guacd.says(['ready', '$1'], ['size', '0', '800', '600']);
		expect(s.state).toBe('connecting');
		guacd.says(
			['img', '1', '14', '0', 'image/png', '64', '32'],
			['blob', '1', btoa('one')],
			['end', '1'],
			['sync', '77']
		);
		await vi.waitFor(() => expect(guacd.take()).toContainEqual(['sync', '77']));
		expect(drawn).toEqual([['one', 'source-over', 64, 32]]);
		expect(s.state).toBe('streaming');
		expect(events).toEqual([['session_start']]);
	});

	test('sends the buttons that are held, the wheel as a press and a release', async () => {
		const { canvas, guacd } = await running();
		const mouse = (type: string, buttons: number) =>
			canvas.dispatchEvent(new MouseEvent(type, { clientX: 40, clientY: 30, buttons }));
		mouse('mousedown', 1);
		mouse('mousemove', 1);
		mouse('mouseup', 0);
		mouse('mousedown', 2);
		expect(guacd.take()).toEqual(['1', '1', '0', '4'].map((mask) => ['mouse', '40', '30', mask]));
		canvas.dispatchEvent(new WheelEvent('wheel', { deltaY: 100, clientX: 40, clientY: 30 }));
		expect(guacd.take()).toEqual(['16', '0'].map((mask) => ['mouse', '40', '30', mask]));
	});

	test('releases the key symbol it pressed, also when Shift went first', async () => {
		const { canvas, guacd } = await running();
		const key = (type: string, key: string, code: string) =>
			canvas.dispatchEvent(new KeyboardEvent(type, { key, code }));
		key('keydown', 'Shift', 'ShiftLeft');
		key('keydown', 'Ö', 'Semicolon');
		key('keyup', 'Shift', 'ShiftLeft');
		key('keyup', 'ö', 'Semicolon');
		expect(guacd.take()).toEqual([
			['key', String(0xffe1), '1'],
			['key', String(0xd6), '1'],
			['key', String(0xffe1), '0'],
			['key', String(0xd6), '0']
		]);
		key('keydown', 'a', 'KeyA');
		canvas.dispatchEvent(new FocusEvent('blur'));
		expect(guacd.take()).toEqual([
			['key', '97', '1'],
			['key', '97', '0']
		]);
	});

	test('sends Ctrl+Alt+Del and text as keys', async () => {
		const { s, guacd } = await running();
		s.sendCtrlAltDel();
		const keys = [0xffe3, 0xffe9, 0xffff].map(String);
		expect(guacd.take()).toEqual([
			...keys.map((key) => ['key', key, '1']),
			...keys.toReversed().map((key) => ['key', key, '0'])
		]);
		expect(s.sendText('ü\r\n')).toBe(true);
		expect(guacd.take()).toEqual(
			['252', '252', '65293', '65293'].map((key, i) => ['key', key, i % 2 ? '0' : '1'])
		);
	});

	test('view only sends neither mouse nor keys nor the clipboard', async () => {
		const { s, canvas, guacd } = await running();
		s.setViewOnly(true);
		canvas.dispatchEvent(new MouseEvent('mousemove'));
		canvas.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', code: 'KeyA' }));
		expect(s.sendClipboard('x')).toBe(false);
		expect(s.sendText('x')).toBe(false);
		expect(guacd.take()).toEqual([]);
	});

	test('keeps streams apart and turns down the ones it has no use for', async () => {
		const { guacd, events } = await running();
		guacd.says(['clipboard', '1', 'text/plain'], ['audio', '2', 'audio/L16'], ['blob', '1', btoa('a')]);
		guacd.says(['blob', '2', btoa('noise')], ['blob', '1', btoa('b')], ['end', '2'], ['end', '1']);
		expect(events.at(-1)).toEqual(['clipboard_remote', { text: 'ab' }]);
		expect(guacd.take()).toEqual([['ack', '2', 'Not supported', '256']]);
	});

	test('sends the clipboard as a stream', async () => {
		const { s, guacd } = await running();
		s.sendClipboard('grün €');
		const [start, blob, end] = guacd.take();
		expect([start, end]).toEqual([
			['clipboard', '0', 'text/plain'],
			['end', '0']
		]);
		expect(new TextDecoder().decode(blobBytes([blob![2]!]))).toBe('grün €');
	});

	test('shows the first reason of an end, asks for the password when that was refused', async () => {
		const failed = await session();
		failed.guacd.says(['error', 'The server is gone.', '519'], ['error', 'Aborted. See logs.', '776']);
		expect(failed.events).toEqual([['error', 'The server is gone.']]);
		const refused = await session();
		refused.guacd.says(['error', 'Authentication failure', '769']);
		expect(refused.events).toEqual([['login_error', 'Authentication failure']]);
		expect(refused.s.state).toBe('waiting_password');
		refused.guacd.onclose?.();
		expect(refused.s.state).toBe('waiting_password');
		const asked = await session();
		asked.guacd.says(['required', 'password']);
		expect(asked.events).toEqual([['password_required']]);
	});

	test('passes on the reason of a refusal, and only when there is one', async () => {
		const refused = await session();
		refused.guacd.says(['error', 'The computer offers no TLS encryption.', '515', 'rdp_no_tls']);
		expect(refused.events).toEqual([
			['error', 'The computer offers no TLS encryption.', { reason: 'rdp_no_tls' }]
		]);
		const failed = await session();
		failed.guacd.says(['error', 'Connection failed', '519']);
		expect(failed.events).toEqual([['error', 'Connection failed']]);
	});

	test('offers the certificate the server could not check', async () => {
		const { guacd, events } = await session();
		const fingerprint = 'ab'.repeat(32);
		const message = `The computer's certificate is not trusted. Fingerprint: ${fingerprint}`;
		guacd.says(['error', message, '515']);
		expect(events[0]).toEqual(['certificate_required', { message, fingerprint }]);
	});
});

describe('the picture', () => {
	test('draws in the order of the instructions while an image still decodes', async () => {
		const display = new GuacamoleDisplay(document.createElement('canvas'));
		let decoded!: (bitmap: ImageBitmap) => void;
		display.handle('size', ['0', '100', '100']);
		display.image(14, 0, 5, 6, new Promise((resolve) => (decoded = resolve)));
		display.handle('rect', ['0', '1', '2', '3', '4']);
		display.handle('cfill', ['12', '0', '255', '0', '0', '255']);
		expect(drawn).toEqual([]);
		decoded({ name: 'late', width: 9, height: 9, close() {} } as never);
		await vi.waitFor(() => expect(drawn).toHaveLength(2));
		expect(drawn).toEqual([
			['late', 'source-over', 5, 6],
			['fill', 'rgba(255, 0, 0, 1)', 1, 2, 3, 4]
		]);
	});

	test('goes on after an image the browser cannot read', async () => {
		const display = new GuacamoleDisplay(document.createElement('canvas'));
		const done = vi.fn();
		display.image(14, 0, 0, 0, Promise.reject(new Error('no image')));
		display.frame(done);
		await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
	});

	test('fits a screen of another size and finds the remote position under the mouse', () => {
		const box = document.createElement('div');
		const canvas = document.createElement('canvas');
		box.append(canvas);
		box.getBoundingClientRect = () => ({ width: 1000, height: 500 }) as DOMRect;
		const display = new GuacamoleDisplay(canvas);
		display.handle('size', ['0', '2000', '500']);
		display.resize();
		expect(display.place).toEqual({ scale: 0.5, x: 0, y: 125 });
		expect(display.toRemote(500, 250)).toEqual({ x: 1000, y: 250 });
		expect(display.toRemote(500, 0)).toEqual({ x: 1000, y: 0 });
	});
});

test('keys as X11 symbols', () => {
	expect(['a', 'A', 'ß', '€', '😀', '\n'].map(charKeysym)).toEqual([
		0x61, 0x41, 0xdf, 0x010020ac, 0x0101f600, 0xff0d
	]);
	const symbol = (key: string, location = 0) => eventKeysym({ key, location });
	expect(symbol('Control', 2)).toBe(0xffe4);
	expect(symbol('7', 3)).toBe(0xffb7);
	expect(symbol('Enter', 3)).toBe(0xff8d);
	expect(symbol('F12')).toBe(0xffc9);
	expect([symbol('Dead'), symbol('AltGraph'), symbol('constructor')]).toEqual([null, null, null]);
});

test('the keyboard layout of the browser language', () => {
	expect(['de', 'de-AT', 'de-CH', 'es', 'es-MX', 'en-US', 'fi'].map(rdpLayout)).toEqual([
		'de-de-qwertz',
		'de-de-qwertz',
		'de-ch-qwertz',
		'es-es-qwerty',
		'es-latam-qwerty',
		'en-us-qwerty',
		'en-us-qwerty'
	]);
});
