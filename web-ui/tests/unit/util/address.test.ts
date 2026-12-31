import { expect, test } from 'vitest';
import { isHttpUrl, splitHostPort } from '#lib/util/address.ts';

test('an http or https address with a host', () => {
	expect(isHttpUrl('http://10.0.0.5:8080/hook')).toBe(true);
	expect(isHttpUrl('https://')).toBe(false);
	expect(isHttpUrl('ftp://example.com')).toBe(false);
});

test('a host and its port', () => {
	expect(splitHostPort('remote.example.com', 21116)).toEqual({ host: 'remote.example.com', port: 21116 });
	expect(splitHostPort('remote.example.com:3000', 21116)).toEqual({ host: 'remote.example.com', port: 3000 });
	expect(splitHostPort('https://api.example.com:21114/x', 1)).toEqual({
		host: 'api.example.com',
		port: 21114
	});
	expect(splitHostPort('[2001:db8::1]:21117', 1)).toEqual({ host: '2001:db8::1', port: 21117 });
	expect(splitHostPort('[2001:db8::1]', 21117)).toEqual({ host: '2001:db8::1', port: 21117 });
	expect(splitHostPort('2001:db8::1', 9)).toEqual({ host: '2001:db8::1', port: 9 });
	expect(splitHostPort('  ', 21117)).toEqual({ host: '', port: 21117 });
});
