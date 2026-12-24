import { describe, expect, test } from 'vitest';
import { avatarColor, avatarUrl, iconName, initials } from '#lib/util/display.ts';
import { platformId, shortPlatform } from '#lib/devices/platform.ts';

describe('initials', () => {
	test('letters and digits only, two at most', () => {
		expect(initials('Linus Rath')).toBe('LR');
		expect(initials('demo_ui_admin')).toBe('DU');
		expect(initials('linus.rath@example.com')).toBe('LR');
		expect(initials('admin')).toBe('AD');
		expect(initials('<img src=x>')).toBe('IS');
		expect(initials('!!! ???')).toBe('');
		expect(initials('')).toBe('');
		expect(initials('élodie')).toBe('ÉL');
		expect(initials('42 support')).toBe('4S');
	});
});

describe('people', () => {
	test('same name, same colour, in 1..6', () => {
		expect(avatarColor('Linus Rath')).toBe(avatarColor(' linus rath '));
		const c = avatarColor('x');
		expect(c).toBeGreaterThanOrEqual(1);
		expect(c).toBeLessThanOrEqual(6);
	});
	test('avatar URL only for numeric ids with a version', () => {
		expect(avatarUrl({ id: 3, avatar_version: 'abc' })).toBe('/api/users/3/avatar?v=abc');
		expect(avatarUrl({ id: 3, avatar_version: 'abc', has_avatar: false })).toBe('');
		expect(avatarUrl({ id: '../x', avatar_version: 'abc' })).toBe('');
		expect(avatarUrl({ id: 3 })).toBe('');
	});
});

describe('platform, version, icons', () => {
	test('platform marks', () => {
		expect(platformId('Windows 11 Pro')).toBe('windows');
		expect(platformId('macOS 15.1')).toBe('apple');
		expect(platformId('Ubuntu 24.04')).toBe('linux');
		expect(platformId('Android 14')).toBe('android');
		expect(platformId('ChromeOS')).toBe('chrome');
		expect(platformId('Plan 9')).toBe('');
		expect(platformId(null)).toBe('');
	});
	test('short platform: the system and its main version', () => {
		expect(shortPlatform('windows / Windows 11 Pro - 11 (26200)')).toBe('Windows 11');
		expect(shortPlatform('windows / Windows Server 2025 Standard Evaluation - 11 (26100)')).toBe(
			'Windows Server 2025'
		);
		expect(shortPlatform('windows / Windows 10 Pro - 10 (19045)')).toBe('Windows 10');
		expect(shortPlatform('cachyos / Linux rolling CachyOS Linux')).toBe('CachyOS Linux');
		expect(shortPlatform('ubuntu / Linux 24.04 Ubuntu')).toBe('Ubuntu 24.04');
		expect(shortPlatform('debian / Linux 12 Debian GNU/Linux')).toBe('Debian 12');
		expect(shortPlatform('macos / macOS 14.5 Sonoma')).toBe('macOS 14');
		expect(shortPlatform('macOS 10.15.7')).toBe('macOS 10.15');
		expect(shortPlatform('Windows 11 Pro')).toBe('Windows 11');
		expect(shortPlatform('Ubuntu 24.04')).toBe('Ubuntu 24.04');
		expect(shortPlatform('Android 14')).toBe('Android 14');
		expect(shortPlatform('Linux')).toBe('Linux');
		// A note in brackets after the kernel version is no distribution name
		expect(shortPlatform('Linux 6.6 (Raspberry Pi)')).toBe('Linux 6.6');
		expect(shortPlatform('raspbian / Linux 6.6 (Raspberry Pi) - 12')).toBe('Linux 6.6');
		expect(shortPlatform('')).toBe('');
		expect(shortPlatform(null)).toBe('');
	});
	test('icon names are meanings or sanitised glyph names', () => {
		expect(iconName('ban')).toBe('block');
		expect(iconName('settings')).toBe('settings');
		expect(iconName('x"><script>')).toBe('xscript');
	});
});
