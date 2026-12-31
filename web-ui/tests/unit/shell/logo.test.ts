/**
 * The logo for dark backgrounds (logo_dark_url): the sign-in page, the
 * sidebar and the remote pages show it in place of a picture logo while
 * the page is dark, and the logo otherwise or without one.
 */
import { cleanup, render } from '@testing-library/svelte';
import { afterEach, describe, expect, test, vi } from 'vitest';
import type { LoginPage } from '../../../src/lib/api/signin.ts';
import { logoAddress, logoPicture } from '../../../src/lib/shell/logo.ts';
import { theme } from '#lib/state/theme.svelte.ts';
import { loginBranding } from '../public/login-page.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));

const LoginBrand = (await import('../../../src/lib/public/LoginBrand.svelte')).default;
const RemoteBrand = (await import('../../../src/lib/remote/RemoteBrand.svelte')).default;

afterEach(() => {
	cleanup();
	theme.shown = 'light';
});

describe('logoPicture', () => {
	test('the dark logo while dark, the logo otherwise', () => {
		expect(logoPicture('/uploads/a.png', '/uploads/b.png', true)).toBe('/uploads/b.png');
		expect(logoPicture('/uploads/a.png', '/uploads/b.png', false)).toBe('/uploads/a.png');
		expect(logoPicture('/uploads/a.png', '', true)).toBe('/uploads/a.png');
		expect(logoPicture('/uploads/a.png', undefined, true)).toBe('/uploads/a.png');
		// an address the pages may not load is none
		expect(logoPicture('/uploads/a.png', 'javascript:alert(1)', true)).toBe('/uploads/a.png');
		expect(logoPicture('/uploads/a.png', '//evil.example/x.png', true)).toBe('/uploads/a.png');
	});

	test('logoAddress takes this server and http(s) only', () => {
		expect(logoAddress('/uploads/a.png')).toBe('/uploads/a.png');
		expect(logoAddress('https://example.com/a.png')).toBe('https://example.com/a.png');
		expect(logoAddress('data:image/png;base64,AA')).toBe('');
		expect(logoAddress(null)).toBe('');
	});
});

const branding = (over: Partial<LoginPage['branding']> = {}) =>
	loginBranding({
		logo_type: 'image',
		logo_url: '/uploads/logo-light.png',
		logo_dark_url: '/uploads/logo-dark.png',
		...over
	});

describe('the pages show the logo for dark backgrounds while dark', () => {
	test('sign-in page', async () => {
		render(LoginBrand, { branding: branding(), appName: 'Nordlicht IT' });
		const img = () => document.querySelector('.login-logo-img');
		expect(img()).toHaveAttribute('src', '/uploads/logo-light.png');
		theme.shown = 'dark';
		await vi.waitFor(() => expect(img()).toHaveAttribute('src', '/uploads/logo-dark.png'));
	});

	test('remote pages', async () => {
		theme.shown = 'dark';
		render(RemoteBrand, { appName: 'Nordlicht IT', branding: branding() });
		expect(document.querySelector('.logo-img')).toHaveAttribute('src', '/uploads/logo-dark.png');
	});

	test('a text logo stays text', () => {
		theme.shown = 'dark';
		render(LoginBrand, { branding: branding({ logo_type: 'text', logo_text: 'Nordlicht' }), appName: 'N' });
		expect(document.querySelector('.login-logo-img')).toBeNull();
	});
});
