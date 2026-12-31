/**
 * The screen and the video of an IoT device follow the device's recording
 * rule: a session that must be recorded starts its recording before the
 * stream opens and records the picture until it ends, and one that can't be
 * recorded, or whose rule the server refuses, never opens the stream.
 */
import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { beforeEach, describe, expect, test, vi } from 'vitest';

const lab = vi.hoisted(() => ({
	rule: { must_record: false, watermark: false },
	ruleError: null as unknown,
	startError: null as unknown,
	log: [] as string[],
	streams: [] as { state(s: string): void }[]
}));

vi.mock('../../../src/lib/api/recordings.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/recordings.ts')>()),
	getRule: async (id: string) => {
		if (lab.ruleError) throw lab.ruleError;
		return { device_id: id, mode: 'on_request', may_record: true, ...lab.rule };
	},
	startRecording: async (body: { kind: string }) => {
		if (lab.startError) throw lab.startError;
		lab.log.push(`start ${body.kind}`);
		return { recording: { id: 'a'.repeat(32) }, mode: 'always', piece_max_bytes: 1 };
	},
	endRecording: async (_id: string, _ms: number, reason: string) => {
		lab.log.push(`end ${reason}`);
		return { success: true };
	}
}));
vi.mock('../../../src/lib/remote/recording/screen.ts', () => ({
	ScreenRecorder: {
		start: async (o: { upload: { finish(r: string, ms: number): Promise<void> } }) => {
			lab.log.push('picture');
			return { stop: (r: string) => o.upload.finish(r, 1), abandon: () => {} };
		}
	}
}));
class Stream {
	connected = false;
	constructor(private onstate: (s: string) => void) {
		lab.streams.push(this);
	}
	state(s: string) {
		this.onstate(s);
	}
	open() {
		lab.log.push('stream');
	}
	close() {}
}
vi.mock('../../../src/lib/devices-area/cdap/desktop.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/devices-area/cdap/desktop.ts')>()),
	hasVideoDecoder: () => true,
	DesktopSession: class extends Stream {
		constructor(o: { events: { onstate(s: string): void } }) {
			super((s) => o.events.onstate(s));
		}
	}
}));
vi.mock('../../../src/lib/devices-area/cdap/streams.ts', () => ({
	cdapSocketUrl: () => 'ws://test/stream',
	VideoSession: class extends Stream {
		constructor(_url: string, _id: string, _canvas: unknown, onstate: (s: string) => void) {
			super(onstate);
		}
	}
}));

const dir = '../../../src/routes/(console)/cdap/devices/[id]';
const { default: DesktopWidget } = await import(`${dir}/DesktopWidget.svelte`);
const { default: VideoWidget } = await import(`${dir}/VideoWidget.svelte`);
const { ApiError } = await import('../../../src/lib/api/client.ts');
const { forgetRules } = await import('../../../src/lib/remote/recording/provider.ts');

const props = { deviceId: 'cdap-1', deviceName: 'Printer', canConnect: true };
const widgets = {
	screen: () => render(DesktopWidget, props),
	video: () => render(VideoWidget, { ...props, widget: { id: 'cam', type: 'video_stream', label: 'Camera' } })
};

beforeEach(() => {
	lab.rule = { must_record: false, watermark: false };
	lab.ruleError = lab.startError = null;
	lab.log = [];
	lab.streams = [];
	forgetRules();
});

describe.each(['screen', 'video'] as const)("the recording rule of an IoT device's %s", (name) => {
	const connect = async () => {
		const view = widgets[name]();
		await fireEvent.click(screen.getByRole('button'));
		return view;
	};

	test('always: recorded from the open stream to the end, with the watermark over it', async () => {
		lab.rule = { must_record: true, watermark: true };
		const { container } = await connect();
		await waitFor(() => expect(lab.log).toEqual(['start screen', 'stream']));
		lab.streams[0]!.state('open');
		await waitFor(() => expect(lab.log).toEqual(['start screen', 'stream', 'picture']));
		await waitFor(() => expect(container.querySelector('[data-watermark]')).not.toBeNull());
		await fireEvent.click(screen.getByRole('button', { name: 'remote.disconnect' }));
		await waitFor(() => expect(lab.log.at(-1)).toBe('end closed'));
	});

	test('a stream that never opens ends the recording that was started for it', async () => {
		lab.rule = { must_record: true, watermark: false };
		await connect();
		await waitFor(() => expect(lab.streams).toHaveLength(1));
		lab.streams[0]!.state('error');
		await waitFor(() => expect(lab.log).toEqual(['start screen', 'stream', 'end closed']));
	});

	test('on request: the stream opens and nothing records it', async () => {
		await connect();
		await waitFor(() => expect(lab.streams).toHaveLength(1));
		lab.streams[0]!.state('open');
		await fireEvent.click(await screen.findByRole('button', { name: 'remote.disconnect' }));
		expect(lab.log).toEqual(['stream']);
	});

	test.each([
		['a rule the account may not read', () => (lab.ruleError = new ApiError('Not allowed.', 403))],
		[
			'a recording that cannot start',
			() => {
				lab.rule = { must_record: true, watermark: false };
				lab.startError = new ApiError('The storage is full.', 507);
			}
		]
	])('%s: the stream never opens, and the widget says why', async (_what, setup) => {
		setup();
		await connect();
		await screen.findByText(/Not allowed\.|The storage is full\./);
		expect(lab.streams).toEqual([]);
	});

	test('Disconnect while the server answers opens no stream and leaves no recording open', async () => {
		lab.rule = { must_record: true, watermark: false };
		await connect();
		await fireEvent.click(screen.getByRole('button', { name: 'remote.disconnect' }));
		await waitFor(() => expect(lab.log.at(-1)).toBe('end closed'));
		expect(lab.streams).toEqual([]);
	});
});
