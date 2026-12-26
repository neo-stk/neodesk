import { vi } from 'vitest';
import type { FileSheetTransfer } from '../../../src/lib/remote/client/file-modal.ts';

type Listener = (...a: never[]) => void;

/** A session's client: its listeners per event, and a file transfer with every method the sheet may call */
export function session(deviceId: string, transfer: Partial<FileSheetTransfer> = {}) {
	const listeners = new Map<string, Listener[]>();
	const fileTransfer: FileSheetTransfer = {
		browseDir: vi.fn(),
		browseParent: vi.fn(),
		uploadFile: vi.fn(),
		downloadFile: vi.fn(),
		cancelTransfer: vi.fn(),
		enabled: true,
		currentPath: '',
		...transfer
	};
	const client = {
		on(ev: string, fn: Listener) {
			listeners.set(ev, [...(listeners.get(ev) ?? []), fn]);
		},
		fileTransfer
	};
	const emit = (ev: string, ...a: unknown[]) =>
		(listeners.get(ev) ?? []).forEach((fn) => fn(...(a as never[])));
	return { deviceId, client, listeners, emit };
}
