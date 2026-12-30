/**
 * Records a picture the console shows outside the viewer (the screen and the
 * video of an IoT device) by the device's rule. prepareCanvas asks the rule
 * before the stream opens and rejects when the session must be recorded and
 * can't be; begin starts the recorder when the stream opens, end finishes
 * the recording, also one that never began.
 */

import { onRecordingFailed, prepare, takePrepared, unavailable } from './provider.ts';
import { ScreenRecorder } from './screen.ts';
import type { TapSession } from './tap.ts';
import type { WatermarkInfo } from './watermark.ts';

export interface CanvasOptions {
	deviceId: string;
	/** Tells pictures of the same device apart */
	part: string;
	canvas: HTMLCanvasElement;
	/** The person the watermark names */
	person: string;
	/** The recording broke off: the session must end */
	onfail: (message: string) => void;
}

export interface CanvasRecording {
	/** What to draw over the picture, null without a watermark */
	readonly watermark: WatermarkInfo | null;
	begin(): Promise<void>;
	end(reason?: string): void;
}

export async function prepareCanvas(opts: CanvasOptions): Promise<CanvasRecording> {
	const session: TapSession = { kind: 'screen', deviceId: opts.deviceId, sessionId: opts.part };
	const rule = await prepare(session);
	const watermark = rule?.watermark ? { name: opts.person, deviceId: opts.deviceId } : null;
	let upload = takePrepared(session);
	let recorder: ScreenRecorder | null = null;
	let ended = false;
	const fail = (err: unknown) => {
		if (ended) return;
		ended = true;
		if (recorder) recorder.abandon('upload_failed');
		else upload?.abandon('recorder_failed');
		opts.onfail(unavailable(err).message);
	};
	if (upload) onRecordingFailed(session, fail);
	return {
		watermark,
		async begin() {
			const mine = upload;
			if (!mine || ended) return;
			upload = null;
			try {
				const started = await ScreenRecorder.start({ canvas: opts.canvas, upload: mine, watermark });
				if (ended) void started.stop('closed');
				else recorder = started;
			} catch (err) {
				fail(err);
			}
		},
		end(reason = 'closed') {
			if (ended) return;
			ended = true;
			if (recorder) void recorder.stop(reason);
			else void upload?.finish(reason, 0);
		}
	};
}
