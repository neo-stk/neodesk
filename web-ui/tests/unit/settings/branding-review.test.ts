/**
 * Settings › Branding and Appearance, the cases a line-by-line read of the
 * branding mode's web side found:
 *
 * - the previews show what the console will show: the brand's accent in
 *   every theme, and NeoDesk's own name, logo and colours in NeoDesk mode;
 * - the console follows a save as the server puts it in effect: the
 *   "Powered by NeoDesk" line stays whatever switch is stored;
 * - a client app save that fails after the appearance was stored keeps
 *   what the shared fields gave it as unsaved, so the next Save sends it;
 * - a logo file picked before the logo became a text is not the clients'.
 */
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import type { Bootstrap } from '../../../src/lib/api/console.ts';
import type { BrandingAnswer } from '../../../src/lib/api/settings.ts';

const answer = (over: Partial<BrandingAnswer> = {}, data: Record<string, unknown> = {}): BrandingAnswer => ({
	data: {
		app_name: 'Nordlicht IT',
		logo_type: 'image',
		logo_url: '/uploads/logo-0000000000000001.png',
		font_heading: 'Lora',
		login_promo_mode: 'classic',
		theme_mode: 'light',
		colors: { accent_blue: '#c2410c' },
		show_powered_by: 'true',
		agent_show_powered_by: 'true',
		...data
	},
	readability: null,
	mode: 'custom',
	can_hide_powered_by: false,
	...over
});

vi.mock('#lib/api/settings.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/settings.ts')>()),
	getBranding: vi.fn(),
	listBackgrounds: vi.fn(async () => []),
	listLocalFonts: vi.fn(async () => []),
	listProfiles: vi.fn(async () => []),
	listThemes: vi.fn(async () => []),
	saveBranding: vi.fn(async (body: Record<string, unknown>) => ({
		data: body,
		readability: null,
		mode: body.branding_mode ?? 'custom',
		can_hide_powered_by: false
	})),
	uploadLogo: vi.fn(async (_file: File, target = 'logo_url') => `/uploads/${target}-new.png`)
}));
vi.mock('#lib/api/clientBranding.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/clientBranding.ts')>()),
	getClientBranding: vi.fn(async () => ({
		company_name: 'Nordlicht IT',
		support_contact: '',
		phone: '',
		email: '',
		website: '',
		accent_color: '#c2410c',
		logo: { mime: 'image/png', data_base64: 'b2xk', url: '' },
		revision: '1764115200000'
	})),
	saveClientBranding: vi.fn(async (b: Record<string, unknown>) => ({ ...b, revision: '1764115300000' }))
}));

import * as settingsApi from '../../../src/lib/api/settings.ts';
import * as clientApi from '../../../src/lib/api/clientBranding.ts';
import AppearanceTab from '../../../src/lib/settings/tabs/AppearanceTab.svelte';
import BrandingTab from '../../../src/lib/settings/tabs/BrandingTab.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';
import { theme } from '#lib/state/theme.svelte.ts';

const palettes = theme.palettes;

beforeEach(() => {
	session.isSuperAdmin = true;
	theme.palettes = {
		light: { bg_primary: '#ffffff', accent_blue: '#1f6feb' },
		dark: { bg_primary: '#0d1117', accent_blue: '#58a6ff' }
	} as typeof theme.palettes;
	vi.mocked(settingsApi.getBranding).mockImplementation(async () => answer());
	vi.mocked(settingsApi.saveBranding).mockClear();
	vi.mocked(settingsApi.uploadLogo).mockClear();
	vi.mocked(clientApi.saveClientBranding).mockClear();
});

afterEach(() => {
	cleanup();
	session.isSuperAdmin = false;
	session.raw = null;
	theme.palettes = palettes;
});

async function loaded(tab: typeof BrandingTab | typeof AppearanceTab = BrandingTab) {
	render(tab);
	await vi.waitFor(() => expect(document.querySelector('.branding-form[aria-busy="false"]')).not.toBeNull());
	if (tab === BrandingTab) {
		await vi.waitFor(() =>
			expect(document.getElementById('client-app')?.querySelector('.cb-revision')).not.toBeEmptyDOMElement()
		);
	}
}

const preview = () => document.getElementById('theme-preview')!;
const accent = () => preview().style.getPropertyValue('--pv-accent');

const save = async (user: ReturnType<typeof userEvent.setup>) =>
	user.click(screen.getByRole('button', { name: 'Save changes' }));

describe('the console preview', () => {
	test('on the Branding tab has the accent colour in a light, dark or system theme', async () => {
		await loaded();
		expect(accent()).toBe('#c2410c');
		const field = screen.getByLabelText('client_branding.accent_color', {
			selector: 'input:not([type=color])'
		});
		await fireEvent.input(field, { target: { value: '#0f766e' } });
		expect(accent()).toBe('#0f766e');
		// No colour of the brand: the theme's own accent
		await fireEvent.input(field, { target: { value: '' } });
		expect(accent()).toBe('#1f6feb');
	}, 20_000);

	test('shows the accent in the shade the theme shows: lighter on dark, darker on light, as it is where it reads', async () => {
		// A navy on the dark theme, as the server shades it (readableAccent in console/branding/css.go)
		vi.mocked(settingsApi.getBranding).mockImplementation(async () =>
			answer({}, { theme_mode: 'dark', colors: { accent_blue: '#1e3a8a' } })
		);
		await loaded();
		expect(accent()).toBe('#7889b9');
		const field = screen.getByLabelText('client_branding.accent_color', {
			selector: 'input:not([type=color])'
		});
		// The dark theme's own blue reads there and stays
		await fireEvent.input(field, { target: { value: '#58a6ff' } });
		expect(accent()).toBe('#58a6ff');
		cleanup();
		await loaded(AppearanceTab);
		expect(accent()).toBe('#7889b9');
		expect(preview()).toHaveTextContent('Nordlicht IT');
		cleanup();
		// The same blue on the light theme
		vi.mocked(settingsApi.getBranding).mockImplementation(async () =>
			answer({}, { theme_mode: 'light', colors: { accent_blue: '#58a6ff' } })
		);
		await loaded();
		expect(accent()).toBe('#396ca6');
	}, 20_000);

	test('on the Branding tab has every stored colour with the custom theme', async () => {
		vi.mocked(settingsApi.getBranding).mockImplementation(async () =>
			answer({}, { theme_mode: 'custom', colors: { accent_blue: '#c2410c', bg_primary: '#fff7ed' } })
		);
		await loaded();
		expect(accent()).toBe('#c2410c');
		expect(preview().style.getPropertyValue('--pv-bg')).toBe('#fff7ed');
	}, 20_000);

	test("on the Appearance tab is NeoDesk's own in NeoDesk mode, whatever is stored", async () => {
		vi.mocked(settingsApi.getBranding).mockImplementation(async () => answer({ mode: 'neodesk' }));
		await loaded(AppearanceTab);
		expect(preview()).not.toHaveTextContent('Nordlicht IT');
		expect(preview().querySelector('img.logo')).toBeNull();
		expect(accent()).toBe('#1f6feb');
		expect(preview().querySelector<HTMLElement>('.name')?.style.fontFamily ?? '').toBe('');
	}, 20_000);
});

describe('the default theme in NeoDesk mode', () => {
	test('offers no Custom theme, and shows System while the custom theme is the stored one', async () => {
		const user = userEvent.setup();
		vi.mocked(settingsApi.getBranding).mockImplementation(async () =>
			answer(
				{ mode: 'neodesk' },
				{ theme_mode: 'custom', colors: { accent_blue: '#7c3aed', bg_primary: '#fff7ed' } }
			)
		);
		await loaded(AppearanceTab);
		const row = document.getElementById('theme-mode-selector')!;
		const choices = within(row).getAllByRole('radio');
		expect(choices.map((c) => c.getAttribute('value') ?? (c as HTMLInputElement).value)).toEqual([
			'system',
			'light',
			'dark'
		]);
		expect(within(row).getByRole('radio', { name: 'theme.auto' })).toBeChecked();
		expect(document.getElementById('theme-mode-what')).toHaveTextContent('settings.appearance.mode_system');
		// Nothing is changed by showing it, and the preview is NeoDesk's own
		expect(screen.queryByRole('region', { name: 'Unsaved changes' })).toBeNull();
		expect(preview().style.getPropertyValue('--pv-bg')).toBe('#ffffff');

		// A theme picked here is saved in place of the stored custom one
		await user.click(within(row).getByRole('radio', { name: 'theme.dark' }));
		await save(user);
		await vi.waitFor(() => expect(settingsApi.saveBranding).toHaveBeenCalledTimes(1));
		expect(vi.mocked(settingsApi.saveBranding).mock.calls[0]![0]).toMatchObject({ theme_mode: 'dark' });
	}, 20_000);

	test('custom mode keeps the Custom theme', async () => {
		vi.mocked(settingsApi.getBranding).mockImplementation(async () => answer({}, { theme_mode: 'custom' }));
		await loaded(AppearanceTab);
		const row = document.getElementById('theme-mode-selector')!;
		expect(within(row).getByRole('radio', { name: 'theme.custom' })).toBeChecked();
	}, 20_000);
});

describe('the console after a save', () => {
	const boot = () =>
		({
			branding: { app_name: 'Nordlicht IT', show_powered_by: true, revision: '1' }
		}) as unknown as Bootstrap;

	test('keeps the "Powered by NeoDesk" line when the stored switch is off and the server may not hide it', async () => {
		const user = userEvent.setup();
		vi.mocked(settingsApi.getBranding).mockImplementation(async () =>
			answer({}, { show_powered_by: 'false', agent_show_powered_by: 'false' })
		);
		session.raw = boot();
		await loaded();
		await user.type(screen.getByLabelText('branding.footer_text'), '(c) Nordlicht IT');
		await save(user);
		await vi.waitFor(() => expect(session.raw?.branding.footer_text).toBe('(c) Nordlicht IT'));
		expect(session.raw?.branding.show_powered_by).toBe(true);
	}, 20_000);

	test('follows the stored switch on a server that may hide the line', async () => {
		const user = userEvent.setup();
		vi.mocked(settingsApi.getBranding).mockImplementation(async () =>
			answer({ can_hide_powered_by: true }, { show_powered_by: 'false' })
		);
		vi.mocked(settingsApi.saveBranding).mockImplementationOnce(async (body) => ({
			data: body,
			readability: null,
			mode: 'custom',
			can_hide_powered_by: true
		}));
		session.raw = boot();
		await loaded();
		await user.type(screen.getByLabelText('branding.footer_text'), '(c) Nordlicht IT');
		await save(user);
		await vi.waitFor(() => expect(session.raw?.branding.footer_text).toBe('(c) Nordlicht IT'));
		expect(session.raw?.branding.show_powered_by).toBe(false);
	}, 20_000);
});

describe('a client app save that fails after the appearance was stored', () => {
	test('keeps the name for the clients as unsaved, and the next Save sends it', async () => {
		const user = userEvent.setup();
		vi.mocked(clientApi.saveClientBranding).mockImplementationOnce(async () => {
			throw new Error('502');
		});
		await loaded();
		const name = screen.getByLabelText('branding.app_name');
		await user.clear(name);
		await user.type(name, 'Nordlicht Support');
		await save(user);
		await vi.waitFor(() => expect(clientApi.saveClientBranding).toHaveBeenCalledTimes(1));
		expect(settingsApi.saveBranding).toHaveBeenCalledTimes(1);
		// The appearance is stored; what the clients did not get is still listed
		const bar = await screen.findByRole('region', { name: 'Unsaved changes' });
		await vi.waitFor(() => expect(bar).toHaveTextContent('client_branding.save_failed'));
		expect(bar).toHaveTextContent('client_branding.company_name');
		expect(bar).toHaveTextContent('Nordlicht Support');

		await save(user);
		await vi.waitFor(() => expect(clientApi.saveClientBranding).toHaveBeenCalledTimes(2));
		expect(vi.mocked(clientApi.saveClientBranding).mock.calls[1]![0]).toMatchObject({
			company_name: 'Nordlicht Support'
		});
		// The appearance is not sent a second time
		expect(settingsApi.saveBranding).toHaveBeenCalledTimes(1);
		await vi.waitFor(() => expect(screen.queryByRole('region', { name: 'Unsaved changes' })).toBeNull());
	}, 20_000);
});

describe('a logo file picked before the logo became a text', () => {
	test('does not become the logo of the clients', async () => {
		const user = userEvent.setup();
		await loaded();
		const picker = screen.getByLabelText('branding.logo_image_upload', {
			selector: 'input[type=file]'
		}) as HTMLInputElement;
		Object.defineProperty(picker, 'files', {
			value: [new File(['png!'], 'logo.png', { type: 'image/png' })],
			writable: true,
			configurable: true
		});
		await fireEvent.change(picker);
		await user.click(screen.getByRole('radio', { name: 'branding.logo_type_text' }));
		await user.type(screen.getByLabelText('branding.logo_text'), 'Nordlicht');
		await save(user);
		await vi.waitFor(() => expect(settingsApi.saveBranding).toHaveBeenCalledTimes(1));
		await vi.waitFor(() => expect(screen.queryByRole('region', { name: 'Unsaved changes' })).toBeNull());
		// The logo is a text now, so the clients lose the picture they had (branding-client-pictures.test.ts)
		expect(clientApi.saveClientBranding).toHaveBeenCalledTimes(1);
		expect(vi.mocked(clientApi.saveClientBranding).mock.calls[0]![0]).not.toHaveProperty('logo');
	}, 20_000);
});
