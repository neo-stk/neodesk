/**
 * Records a terminal of the console (a CDAP device's shell, a MeshAgent's
 * shell) through the tap, without changing the terminal widget: the
 * widget's TerminalConnect is wrapped, so the text the terminal shows,
 * what the person types and the terminal's size go to the tap on the way.
 *
 * Before the shell opens, requireRecording asks the device's rule. A
 * terminal that must be recorded and can't be doesn't open: the widget
 * shows the reason. When its recording fails later, the terminal ends.
 */

import type { TerminalConnect, TerminalConnection, TerminalSession } from '#lib/remote/terminal/terminal.ts';
import { onRecordingFailed } from './provider.ts';
import { requireRecording, sessionTap, type TapSession } from './tap.ts';

const enc = new TextEncoder();
const bytes = (data: string | Uint8Array) => (typeof data === 'string' ? enc.encode(data) : data);

/** A connection that does nothing (the shell did not open) */
const nothing: TerminalConnection = { input() {}, resize() {}, close() {} };

export function recordedConnect(inner: TerminalConnect, who: () => TapSession): TerminalConnect {
	return async (session: TerminalSession) => {
		const s = who();
		try {
			await requireRecording(s);
		} catch (err) {
			session.status('error', err instanceof Error ? err.message : String(err));
			return nothing;
		}
		const tap = sessionTap(s);
		if (!tap) return inner(session);
		tap.resize(session.cols, session.rows);
		let conn: TerminalConnection | null = null;
		let ended = false;
		const end = (reason: string) => {
			if (ended) return;
			ended = true;
			tap.end(reason);
		};
		onRecordingFailed(s, (err) => {
			end('upload_failed');
			session.status('error', err.message);
			conn?.close();
		});
		const tapped: TerminalSession = {
			write(data) {
				tap.output(bytes(data));
				session.write(data);
			},
			writeln(text) {
				tap.output(bytes(text + '\r\n'));
				session.writeln(text);
			},
			clear: () => session.clear(),
			focus: () => session.focus(),
			get cols() {
				return session.cols;
			},
			get rows() {
				return session.rows;
			},
			status(state, message) {
				if (state === 'closed' || state === 'error') end(state);
				session.status(state, message);
			}
		};
		try {
			conn = await inner(tapped);
		} catch (err) {
			end('error');
			throw err;
		}
		const open = conn;
		return {
			input(data) {
				tap.input(bytes(data));
				open.input(data);
			},
			resize(cols, rows) {
				tap.resize(cols, rows);
				open.resize(cols, rows);
			},
			close() {
				end('closed');
				open.close();
			}
		};
	};
}
