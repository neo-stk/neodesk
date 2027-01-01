import { expect, test } from 'vitest';
import { urlForTab } from '../../../src/lib/util/tab-url.ts';

test('the standard tab drops the parameter, the others set it, other parameters stay', () => {
	const url = new URL('http://x/app/automation?tab=alerts&q=1');
	expect(urlForTab(url, 'rules', 'rules').search).toBe('?q=1');
	expect(urlForTab(url, 'commands', 'rules').search).toBe('?tab=commands&q=1');
	expect(urlForTab(new URL('http://x/fleet?a=1'), 'resources').search).toBe('?a=1&tab=resources');
});
