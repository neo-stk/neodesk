/**
 * The dev mock device: its file transfer and local files answer in the
 * shapes the file sheet reads.
 */
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import type { ClientOptions } from '../../../src/lib/remote/viewer-client.ts';

type MockModule = typeof import('../../../src/lib/remote/client/mock-session.ts');

const FIRST = '900100012';
const w = window as unknown as Record<string, unknown>;

/** The mock reads the page's scenario and first device when it loads */
async function loadMock(): Promise<MockModule> {
	vi.resetModules();
	w.__mockRemote = { scenario: 'ok' };
	w.__initialDeviceId = FIRST;
	return import('../../../src/lib/remote/client/mock-session.ts');
}

function session(m: MockModule) {
	const canvas = document.createElement('canvas');
	document.body.appendChild(canvas);
	return new m.MockRemoteSession(canvas, { deviceId: FIRST } as ClientOptions);
}

beforeEach(() => {
	vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'] });
	vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null);
	vi.stubGlobal('requestAnimationFrame', () => 1);
	vi.stubGlobal('cancelAnimationFrame', () => {});
});

afterEach(() => {
	vi.useRealTimers();
	vi.unstubAllGlobals();
	document.body.innerHTML = '';
	Reflect.deleteProperty(window, '__mockRemote');
	Reflect.deleteProperty(window, '__initialDeviceId');
});

describe('mock files', () => {
	test('the device lists its home folder without hidden files until asked', async () => {
		const m = await loadMock();
		const s = session(m);
		const dirs: { path: string; entries: { name: string }[] }[] = [];
		s.on('file_dir', (d: never) => dirs.push(d));
		s.fileTransfer.browseDir('');
		await vi.advanceTimersByTimeAsync(400);
		expect(dirs[0]?.path).toBe('/home/demo');
		expect(dirs[0]?.entries.map((e) => e.name)).not.toContain('.bashrc');
		s.fileTransfer.setShowHidden(true);
		await vi.advanceTimersByTimeAsync(400);
		expect(dirs[1]?.entries.map((e) => e.name)).toContain('.bashrc');
	});

	test('a local folder walks to the shape the file transfer uploads', async () => {
		const m = await loadMock();
		const local = new m.MockLocalFiles();
		expect(local.hasRoot).toBe(true);
		expect(local.currentPath).toBe('Review files');
		const scripts = (await local.listCurrent()).find((e) => e.name === 'Scripts');
		const walk = await local.walkFolder(scripts);
		expect(walk.rootName).toBe('Scripts');
		expect(walk.files.map((f) => [f.relativePath, f.size])).toEqual([
			['Scripts/cleanup.ps1', 6 * 1024],
			['Scripts/collect-logs.sh', 3 * 1024]
		]);

		const s = session(m);
		s.fileTransfer.uploadFolder(walk, '/home/demo');
		await vi.advanceTimersByTimeAsync(3000);
		expect(s.fileTransfer._tree['/home/demo']?.some((e) => e.name === 'Scripts' && e.isDir)).toBe(true);
		expect(s.fileTransfer._tree['/home/demo/Scripts']?.map((e) => e.name)).toEqual([
			'cleanup.ps1',
			'collect-logs.sh'
		]);
	});
});
