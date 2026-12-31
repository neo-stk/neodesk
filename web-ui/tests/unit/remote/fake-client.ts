import { vi } from 'vitest';

type Listener = (...args: unknown[]) => void;

/** The viewer's RustDesk client without a device: emit() plays what the device sends */
export class FakeClient {
	static made: FakeClient[] = [];
	listeners = new Map<string, Listener[]>();
	viewOnly = false;
	renderer = { resize: vi.fn() };
	/** What the viewer reads as end-to-end encryption; unset until the test sets it */
	encrypted: boolean | undefined = undefined;
	relayUUID = 'relay-uuid-1';
	_state = 'idle';
	/** What was typed on the device */
	keys: string[] = [];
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
	disconnect = vi.fn();
	authenticate = vi.fn();
	askWithoutPassword = vi.fn(async () => {});
	answers: Uint8Array[] = [];
	authenticateWith = vi.fn(
		async (answer: (salt: string, challenge: string) => Promise<Uint8Array | null>) => {
			const hash = await answer('salt-1', 'challenge-1');
			if (!hash) return false;
			this.answers.push(hash);
			return true;
		}
	);
	sendCtrlAltDel = vi.fn(() => void this.keys.push('sas'));
	sendText = vi.fn((t: string) => (this.keys.push('text:' + t), true));
	sendKeyPress = vi.fn((k: string) => (this.keys.push('key:' + k), true));
	plugins: { id: string; content: Uint8Array }[] = [];
	sendPluginRequest = vi.fn((id: string, content: Uint8Array) => (this.plugins.push({ id, content }), true));
	setAudioMuted = vi.fn();
	setSessionActive = vi.fn();
	setQualityPreset = vi.fn();
	setScaleMode = vi.fn();
	setCodec = vi.fn();
	setViewOnly = vi.fn((on: boolean) => {
		this.viewOnly = on;
	});
	setDisableClipboard = vi.fn();
	getMonitors = () => [];
}
