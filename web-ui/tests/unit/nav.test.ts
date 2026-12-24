// @vitest-environment node
import { describe, expect, test, vi } from 'vitest';

// A build for another base: link() puts it in front of every page
vi.mock('$app/paths', () => ({ resolve: (p: string) => '/console' + (p || '/') }));

describe('at the root', () => {
	test('every link and path stays as it is', async () => {
		vi.resetModules();
		vi.doMock('$app/paths', () => ({ resolve: (p: string) => p || '/' }));
		const nav = await import('#lib/nav.ts');
		expect(nav.base).toBe('');
		expect(nav.link('/devices?open=1')).toBe('/devices?open=1');
		expect(nav.link('/')).toBe('/');
		expect(nav.appPath('/devices')).toBe('/devices');
	});
});
