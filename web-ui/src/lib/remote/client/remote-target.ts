/**
 * NeoDesk Remote Target viewer.
 *
 * A Guacamole protocol client for the screen, mouse, keyboard and clipboard
 * of RDP and VNC sessions (guacd 1.5). It asks for no sound and turns every
 * other stream down.
 */
import { browserTimeZone } from '#lib/i18n/format.ts';
import { GuacamoleDisplay } from './guac-display.ts';
import { KEYSYM, charKeysym, eventKeysym, rdpLayout } from './guac-keysym.ts';
import {
	GUAC_UNAUTHORIZED,
	GUAC_UNSUPPORTED,
	GuacamoleParser,
	blobBytes,
	encodeInstruction,
	textBlobs,
	type GuacamoleInstruction
} from './guac-protocol.ts';
import { page } from './page.ts';
import { WheelAccumulator } from './wheel.ts';

export interface RemoteTargetOptions {
	deviceId?: string;
}

/** What this client can do for the toolbar */
export interface RemoteTargetCapabilities {
	clipboard: boolean;
	mouse: boolean;
	keyboard: boolean;
	fileTransfer: boolean;
	audio: boolean;
	multiMonitor: boolean;
	recording: boolean;
}

/** An event listener; each event has its own arguments (see the emit calls) */
export type RemoteTargetListener = (...args: never[]) => void;

/** An image guacd sends in blobs, drawn at its end */
interface ImageStream {
	kind: 'image';
	mime: string;
	/** base64, each its own */
	chunks: string[];
	done: (blob: Blob) => void;
}

/** The device's clipboard, sent in blobs */
interface ClipboardStream {
	kind: 'clipboard';
	mime: string;
	chunks: string[];
}

/** How long the size of the page must stay before the remote screen follows it */
const RESIZE_WAIT_MS = 300;

/** The mouse buttons of an event as guacd's mask: left 1, middle 2, right 4 */
function buttonMask(event: MouseEvent): number {
	return (event.buttons & 1) | (event.buttons & 4 ? 2 : 0) | (event.buttons & 2 ? 4 : 0);
}
const WHEEL_UP = 8;
const WHEEL_DOWN = 16;

export class RemoteTargetSession {
	canvas: HTMLCanvasElement;
	opts: RemoteTargetOptions;
	listeners: Map<string, RemoteTargetListener[]>;
	socket: WebSocket | null;
	parser: GuacamoleParser;
	display: GuacamoleDisplay;
	/** The streams guacd has open, by their number */
	streams: Map<string, ImageStream | ClipboardStream>;
	password: string;
	viewOnly: boolean;
	// The device's clipboard reaches the operator's only for the active tab, with Disable clipboard off
	clipboardDisabled: boolean;
	sessionActive: boolean;
	state: string;
	renderer: { resize: () => void };
	capabilities: RemoteTargetCapabilities;
	/** The symbols of the keys held down, by KeyboardEvent.code */
	keys: Map<string, number>;
	wheel: WheelAccumulator;
	/** The size the remote was last asked for */
	private asked = '';
	private resizeTimer: ReturnType<typeof setTimeout> | undefined;
	/** guacd said why it ends: what follows is only the end */
	private failed = false;

	constructor(canvas: HTMLCanvasElement, opts?: RemoteTargetOptions | null) {
		this.canvas = canvas;
		this.opts = opts || {};
		this.listeners = new Map();
		this.socket = null;
		this.parser = new GuacamoleParser();
		this.display = new GuacamoleDisplay(canvas);
		this.streams = new Map();
		this.password = '';
		this.viewOnly = false;
		this.clipboardDisabled = false;
		this.sessionActive = true;
		this.state = 'idle';
		this.renderer = { resize: () => this.resize() };
		this.capabilities = {
			clipboard: true,
			mouse: true,
			keyboard: true,
			fileTransfer: false,
			audio: false,
			multiMonitor: false,
			recording: false
		};
		this.keys = new Map();
		this.wheel = new WheelAccumulator();
		this._bindInput();
	}

	on(name: string, callback: RemoteTargetListener): this {
		if (!this.listeners.has(name)) this.listeners.set(name, []);
		this.listeners.get(name)?.push(callback);
		return this;
	}

	emit(name: string, ...args: unknown[]): void {
		for (const callback of this.listeners.get(name) || []) {
			try {
				Reflect.apply(callback, undefined, args);
			} catch {
				/* UI listeners are isolated */
			}
		}
	}

	setState(state: string): void {
		this.state = state;
		this.emit('state', state);
	}

	connect(): Promise<void> {
		const mode = String(page().__capabilities?.remote_target_config?.credential_mode || 'prompt');
		if (mode === 'prompt' && !this.password) {
			this.setState('waiting_password');
			this.emit('password_required');
			return Promise.resolve();
		}
		return this._open();
	}

	authenticate(password: string): Promise<void> {
		this.password = String(password || '');
		return this._open();
	}

	_open(): Promise<void> {
		// The session before this one ends without a word: only the new one counts
		this._end();
		this.parser = new GuacamoleParser();
		this.streams.clear();
		this.display.reset();
		this.keys.clear();
		this.failed = false;
		this.setState('connecting');
		const id = encodeURIComponent(this.opts.deviceId || '');
		const scheme = location.protocol === 'https:' ? 'wss:' : 'ws:';
		const socket = new WebSocket(`${scheme}//${location.host}/ws/remote-target/${id}`);
		// Binary messages come as bytes the decoder below reads, not as Blobs
		socket.binaryType = 'arraybuffer';
		this.socket = socket;
		socket.onopen = () => {
			this._send('select', String(page().__capabilities?.remote_protocol || 'rdp'));
		};
		socket.onmessage = (event: MessageEvent<unknown>) => {
			const data = event.data;
			// TextDecoder takes bytes only
			if (typeof data !== 'string' && !(data instanceof ArrayBuffer || ArrayBuffer.isView(data))) return;
			const text = typeof data === 'string' ? data : new TextDecoder().decode(data);
			try {
				for (const instruction of this.parser.feed(text)) this._handle(instruction);
			} catch (error) {
				this.emit('error', errorMessage(error) || 'Invalid remote target protocol');
				this.disconnect();
			}
		};
		socket.onerror = () => {
			this.emit('error', 'RDP/VNC gateway connection failed');
			this.setState('error');
		};
		socket.onclose = () => {
			if (this.state !== 'error') this.setState('disconnected');
			this.emit('disconnected');
		};
		return Promise.resolve();
	}

	_handle(instruction: GuacamoleInstruction): void {
		const [opcode = '', ...args] = instruction;
		const [stream = '0'] = args;
		if (this.display.handle(opcode, args)) return;
		switch (opcode) {
			case 'args':
				this._sendConnect(args);
				break;
			case 'img': {
				// stream, channel mask, layer, type, x, y
				const mime = args[3] || 'image/png';
				let done: (blob: Blob) => void = () => {};
				const image = new Promise<Blob>((resolve) => (done = resolve)).then((blob) =>
					createImageBitmap(blob)
				);
				this.streams.set(stream, { kind: 'image', mime, chunks: [], done });
				this.display.image(
					Number(args[1]) || 0,
					Number(args[2]) || 0,
					Number(args[4]) || 0,
					Number(args[5]) || 0,
					image
				);
				break;
			}
			case 'clipboard':
				this.streams.set(stream, { kind: 'clipboard', mime: args[1] || 'text/plain', chunks: [] });
				break;
			case 'audio':
			case 'video':
			case 'file':
			case 'pipe':
			case 'argv':
				this._send('ack', stream, 'Not supported', GUAC_UNSUPPORTED);
				break;
			case 'blob':
				this.streams.get(stream)?.chunks.push(args[1] || '');
				break;
			case 'end':
				this._endStream(stream);
				break;
			case 'sync':
				// guacd paces its frames by the answer, so it goes once this one is drawn
				this.display.frame(() => {
					this._send('sync', args[0] || '0');
					// The first frame's end: guacd reached the target and signed in there
					if (this.state === 'connecting') {
						this.setState('streaming');
						this.emit('session_start');
					}
				});
				break;
			case 'required':
				// The target wants to know more than the server had: the password is what a person can add
				this._ask();
				break;
			case 'error':
				// The third value is the server's own: the reason of a refusal
				this._fail(args[0] || 'RDP/VNC connection failed', Number(args[1]) || 0, args[2]);
				break;
			case 'disconnect':
				this.socket?.close();
				break;
		}
	}

	_endStream(index: string): void {
		const stream = this.streams.get(index);
		if (!stream) return;
		this.streams.delete(index);
		const bytes = blobBytes(stream.chunks);
		if (stream.kind === 'image') {
			stream.done(new Blob([bytes], { type: stream.mime }));
			return;
		}
		if (this.clipboardDisabled || !this.sessionActive || !stream.mime.startsWith('text/plain')) return;
		this.emit('clipboard_remote', { text: new TextDecoder().decode(bytes) });
	}

	/** Ends the connection without telling the page */
	_end(): void {
		if (this.socket) this.socket.onmessage = this.socket.onerror = this.socket.onclose = null;
		this.disconnect();
	}

	/** Asks for the password and ends this try; authenticate starts the next one */
	_ask(): void {
		this.failed = true;
		this._end();
		this.setState('waiting_password');
		this.emit('password_required');
	}

	_fail(message: string, status: number, reason?: string): void {
		// guacd tells the cause first, then that the session was aborted
		if (this.failed) return;
		this.failed = true;
		const fingerprint =
			message
				.match(/(?:fingerprint|thumbprint)[:=\s]+([a-f0-9: -]{32,128})/i)?.[1]
				?.replace(/[^a-f0-9]/gi, '')
				.toLowerCase() || '';
		if (fingerprint) this.emit('certificate_required', { message, fingerprint });
		// A password someone typed was wrong: they get another try, and nothing says the session ended
		if (status === GUAC_UNAUTHORIZED && this.password) {
			this.password = '';
			this._end();
			this.setState('waiting_password');
			this.emit('login_error', message);
			return;
		}
		if (reason) this.emit('error', message, { reason });
		else this.emit('error', message);
		this.setState('error');
	}

	_sendConnect(names: string[]): void {
		const config = page().__capabilities?.remote_target_config || {};
		const { width, height } = this._viewport();
		this.asked = `${width}x${height}`;
		this._send('size', width, height, 96);
		// guacd's RDP client ends without a word unless all three came, also when there is none
		this._send('audio');
		this._send('video');
		this._send('image', 'image/png', 'image/jpeg', 'image/webp');
		const zone = browserTimeZone() || 'UTC';
		this._send('timezone', zone);
		const values = names.map((name): unknown => {
			// The first is the protocol version guacd speaks, which it wants back
			if (name.startsWith('VERSION_')) return name;
			switch (name.toLowerCase()) {
				// The host and port are the server's to fill in
				case 'username':
				case 'user':
					return config.username || '';
				case 'password':
					return this.password;
				case 'width':
					return width;
				case 'height':
					return height;
				case 'dpi':
					return '96';
				case 'resize-method':
					return 'display-update';
				case 'server-layout':
					return rdpLayout(navigator.language);
				case 'disable-audio':
					return 'true';
				case 'timezone':
					return zone;
				default:
					return '';
			}
		});
		this._send('connect', ...values);
	}

	_send(opcode: string, ...args: unknown[]): void {
		if (!this.socket || this.socket.readyState !== WebSocket.OPEN) return;
		this.socket.send(encodeInstruction([opcode, ...args]));
	}

	/** Mouse, keys and clipboard go only to a running session that isn't view only */
	_input(opcode: string, ...args: unknown[]): boolean {
		if (this.viewOnly || this.state !== 'streaming') return false;
		this._send(opcode, ...args);
		return true;
	}

	_mouse(event: MouseEvent, extra = 0): void {
		const rect = this.canvas.getBoundingClientRect();
		const { x, y } = this.display.toRemote(event.clientX - rect.left, event.clientY - rect.top);
		this._input('mouse', x, y, buttonMask(event) | extra);
	}

	_bindInput(): void {
		const { canvas } = this;
		canvas.addEventListener('pointerdown', (event) => {
			// A drag that leaves the picture still ends there
			try {
				canvas.setPointerCapture?.(event.pointerId);
			} catch {
				/* the pointer is gone already */
			}
		});
		for (const name of ['mousemove', 'mousedown', 'mouseup'] as const)
			canvas.addEventListener(name, (event) => this._mouse(event));
		canvas.addEventListener('contextmenu', (event) => event.preventDefault());
		canvas.addEventListener(
			'wheel',
			(event) => {
				if (this.viewOnly) return;
				event.preventDefault();
				const notch = this.wheel.push(event.deltaX, event.deltaY, event.deltaMode, event.timeStamp);
				if (!notch?.dy) return;
				// A notch is a button pressed and let go
				this._mouse(event, notch.dy > 0 ? WHEEL_UP : WHEEL_DOWN);
				this._mouse(event);
			},
			{ passive: false }
		);
		canvas.addEventListener('keydown', (event) => {
			if (this.viewOnly) return;
			event.preventDefault();
			this._keyDown(event);
		});
		canvas.addEventListener('keyup', (event) => {
			if (this.viewOnly) return;
			event.preventDefault();
			this._keyUp(event);
		});
		canvas.addEventListener('blur', () => this.resetKeyboard());
	}

	_keyDown(event: KeyboardEvent): void {
		const keysym = eventKeysym(event);
		if (keysym === null) return;
		const printable = Array.from(event.key).length === 1;
		// AltGr made this character, and Windows holds Ctrl for it too: the remote gets the character alone
		if (printable && event.getModifierState?.('AltGraph')) this._release(/^(Control|Alt)/);
		// A key that repeats keeps its symbol, so its release fits
		const held = this.keys.get(event.code);
		if (held !== undefined && held !== keysym) this._input('key', held, 0);
		if (this._input('key', keysym, 1)) this.keys.set(event.code, keysym);
	}

	_keyUp(event: KeyboardEvent): void {
		// The symbol it went down with: Shift may have been let go in between
		const keysym = this.keys.get(event.code);
		this.keys.delete(event.code);
		if (keysym !== undefined) this._input('key', keysym, 0);
		// A Mac tells no key up while Cmd is held
		if (event.key === 'Meta') this.resetKeyboard();
	}

	/** Lets go of the held keys whose code fits */
	_release(codes: RegExp): void {
		for (const [code, keysym] of this.keys) {
			if (!codes.test(code)) continue;
			this.keys.delete(code);
			this._send('key', keysym, 0);
		}
	}

	resetKeyboard(): void {
		this._release(/^/);
	}

	/** Presses the keys in their order and lets them go in the other */
	_press(...keysyms: number[]): boolean {
		for (const keysym of keysyms) if (!this._input('key', keysym, 1)) return false;
		for (const keysym of keysyms.toReversed()) this._input('key', keysym, 0);
		return true;
	}

	sendCtrlAltDel(): void {
		this._press(KEYSYM.control, KEYSYM.alt, KEYSYM.delete);
	}

	sendText(text: string): boolean {
		return Array.from(text.replaceAll('\r\n', '\n')).every((char) => this._press(charKeysym(char)));
	}

	/** This computer's clipboard to the device's */
	sendClipboard(text: string): boolean {
		if (!text || this.clipboardDisabled) return false;
		if (!this._input('clipboard', 0, 'text/plain')) return false;
		for (const blob of textBlobs(text)) this._send('blob', 0, blob);
		this._send('end', 0);
		return true;
	}

	_viewport(): { width: number; height: number } {
		const box = this.canvas.parentElement?.getBoundingClientRect();
		return { width: Math.round(box?.width || 1024), height: Math.round(box?.height || 768) };
	}

	/** The page's place for the screen changed: the picture follows at once, an RDP screen's own size after it */
	resize(): void {
		this.display.resize();
		clearTimeout(this.resizeTimer);
		this.resizeTimer = setTimeout(() => {
			const { width, height } = this._viewport();
			const size = `${width}x${height}`;
			if (this.state !== 'streaming' || size === this.asked) return;
			this.asked = size;
			this._send('size', width, height);
		}, RESIZE_WAIT_MS);
	}

	setViewOnly(value: boolean): void {
		if (value) this.resetKeyboard();
		this.viewOnly = !!value;
	}
	setDisableClipboard(value: boolean): void {
		this.clipboardDisabled = !!value;
	}
	setSessionActive(active: boolean): void {
		this.sessionActive = !!active;
	}
	disconnect(): void {
		clearTimeout(this.resizeTimer);
		if (this.socket && this.socket.readyState < WebSocket.CLOSING) {
			this._send('disconnect');
			this.socket.close();
		}
		this.socket = null;
	}
}

/** error.message as the JS read it: undefined when the caught value has none */
function errorMessage(err: unknown): unknown {
	return typeof err === 'object' && err !== null ? Reflect.get(err, 'message') : undefined;
}
