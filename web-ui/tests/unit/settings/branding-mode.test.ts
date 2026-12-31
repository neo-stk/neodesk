/**
 * Settings › Branding with the branding mode (console/branding/storage.md):
 * the mode is the tab's first control and part of its one save; NeoDesk
 * mode hides the hoster's fields here and on the Appearance tab; a field
 * both stores have is one field that writes to both; a new logo reaches
 * the client app only when it fits the client's limits; the switches of
 * the "Powered by NeoDesk" badge show only on a server that may hide it.
 */
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import type { BrandingAnswer } from '../../../src/lib/api/settings.ts';

const answer = (over: Partial<BrandingAnswer> = {}): BrandingAnswer => ({
	data: {
		app_name: 'Nordlicht IT',
		logo_type: 'image',
		logo_url: '/uploads/logo-0000000000000001.png',
		login_promo_mode: 'classic',
		colors: { accent_blue: '#c2410c' },
		show_powered_by: 'true',
		agent_show_powered_by: 'true'
	},
	readability: null,
	mode: 'custom',
	can_hide_powered_by: false,
	...over
});

vi.mock('#lib/api/settings.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/settings.ts')>()),
	getBranding: vi.fn(async () => answer()),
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

beforeEach(() => {
	session.isSuperAdmin = true;
	vi.mocked(settingsApi.getBranding).mockImplementation(async () => answer());
	vi.mocked(settingsApi.saveBranding).mockClear();
	vi.mocked(settingsApi.uploadLogo).mockClear();
	vi.mocked(clientApi.saveClientBranding).mockClear();
});

afterEach(() => {
	cleanup();
	session.isSuperAdmin = false;
});

async function loaded() {
	render(BrandingTab);
	await vi.waitFor(() => expect(document.querySelector('.branding-form[aria-busy="false"]')).not.toBeNull());
	await screen.findByLabelText('client_branding.support_contact');
	await vi.waitFor(() => expect(screen.getByLabelText('branding.app_name')).toHaveValue('Nordlicht IT'));
}

/** Pick a file in a picker: a writable files list, which jsdom's getter refuses */
async function pick(label: string, file: File) {
	const picker = screen.getByLabelText(label, { selector: 'input[type=file]' }) as HTMLInputElement;
	Object.defineProperty(picker, 'files', { value: [file], writable: true, configurable: true });
	await fireEvent.change(picker);
}

const save = async (user: ReturnType<typeof userEvent.setup>) => {
	await user.click(screen.getByRole('button', { name: 'Save changes' }));
	await vi.waitFor(() => expect(screen.queryByRole('region', { name: 'Unsaved changes' })).toBeNull());
};

/** The element is shown: neither it nor a parent is hidden */
const shown = (id: string) => {
	const el = document.getElementById(id);
	return !!el && !el.closest('[hidden]');
};

describe('the branding mode', () => {
	test('is the first group, two radios that collect in the save bar and go out with Save', async () => {
		const user = userEvent.setup();
		await loaded();
		const group = within(screen.getByRole('radiogroup', { name: 'settings.tab_brand' }));
		const neodesk = group.getByRole('radio', { name: 'NeoDesk' });
		const custom = group.getByRole('radio', { name: 'branding.mode_custom' });
		expect(custom).toBeChecked();
		expect(neodesk).toHaveAccessibleDescription('branding.mode_neodesk_hint');
		expect(custom).toHaveAccessibleDescription('branding.mode_custom_hint');
		// The product's name stays as it is in every language
		expect(document.getElementById(`${neodesk.id}-label`)).toHaveAttribute('translate', 'no');
		const first = document.querySelector('.branding-form .settings-group, .branding-form section');
		expect(first?.id ?? first?.closest('[id]')?.id).toBe('branding-mode');

		await user.click(neodesk);
		// Not an instant switch: nothing is sent before Save
		expect(settingsApi.saveBranding).not.toHaveBeenCalled();
		const bar = screen.getByRole('region', { name: 'Unsaved changes' });
		expect(bar).toHaveTextContent('branding.mode_title: branding.mode_custom → NeoDesk');
		await save(user);
		expect(vi.mocked(settingsApi.saveBranding).mock.calls[0]![0]).toMatchObject({ branding_mode: 'neodesk' });
		// The stored branding goes along unchanged and the client app is not touched
		expect(vi.mocked(settingsApi.saveBranding).mock.calls[0]![0]).toMatchObject({ app_name: 'Nordlicht IT' });
		expect(clientApi.saveClientBranding).not.toHaveBeenCalled();
	}, 20_000);

	test('a save that leaves the mode does not send it', async () => {
		const user = userEvent.setup();
		await loaded();
		await user.type(screen.getByLabelText('branding.footer_text'), '(c) Nordlicht IT');
		await save(user);
		expect(vi.mocked(settingsApi.saveBranding).mock.calls[0]![0]).not.toHaveProperty('branding_mode');
	}, 20_000);

	test('NeoDesk mode hides every other group and says the branding is kept; custom shows them', async () => {
		const user = userEvent.setup();
		vi.mocked(settingsApi.getBranding).mockImplementation(async () => answer({ mode: 'neodesk' }));
		render(BrandingTab);
		await screen.findByLabelText('branding.app_name');
		const groups = [
			'branding-identity',
			'branding-footer',
			'branding-login',
			'branding-agent',
			'branding-viewer'
		];
		await vi.waitFor(() => expect(screen.getByText('branding.mode_kept')).toBeInTheDocument());
		for (const id of groups) expect(shown(id), id).toBe(false);
		await vi.waitFor(() => expect(document.getElementById('client-app')).not.toBeNull());
		expect(shown('client-app')).toBe(false);
		expect(shown('branding-mode')).toBe(true);
		// The console preview shows NeoDesk's own branding
		expect(screen.getByRole('complementary', { name: 'Console preview' })).not.toHaveTextContent(
			'Nordlicht IT'
		);

		await user.click(screen.getByRole('radio', { name: 'branding.mode_custom' }));
		await vi.waitFor(() => {
			for (const id of [...groups, 'client-app']) expect(shown(id), id).toBe(true);
		});
		expect(screen.queryByText('branding.mode_kept')).toBeNull();
	}, 20_000);

	test('the Appearance tab in NeoDesk mode keeps only the default theme, with the line and a link to Branding', async () => {
		vi.mocked(settingsApi.getBranding).mockImplementation(async () => answer({ mode: 'neodesk' }));
		render(AppearanceTab);
		await vi.waitFor(() =>
			expect(document.querySelector('.branding-form[aria-busy="false"]')).not.toBeNull()
		);
		expect(shown('theme-mode-selector')).toBe(true);
		const line = document.getElementById('appearance-mode-kept')!;
		expect(line).toHaveTextContent('branding.mode_kept');
		expect(within(line).getByRole('link', { name: 'settings.tab_brand' })).toHaveAttribute(
			'href',
			expect.stringContaining('/settings?tab=brand')
		);
		for (const id of [
			'branding-theme-select',
			'branding-fonts',
			'branding-background',
			'branding-css',
			'branding-profiles',
			'branding-import-export'
		])
			expect(shown(id), id).toBe(false);
		expect(screen.queryByRole('heading', { name: 'Danger zone' })).toBeNull();
	}, 20_000);

	test('the Appearance tab in custom mode has everything', async () => {
		render(AppearanceTab);
		await vi.waitFor(() =>
			expect(document.querySelector('.branding-form[aria-busy="false"]')).not.toBeNull()
		);
		for (const id of [
			'theme-mode-selector',
			'branding-theme-select',
			'branding-fonts',
			'branding-background',
			'branding-profiles'
		])
			await vi.waitFor(() => expect(shown(id), id).toBe(true));
		expect(document.getElementById('appearance-mode-kept')).toBeNull();
	}, 20_000);
});

describe('one set of fields for both stores', () => {
	test('the product name and the accent colour are one field each and write to both', async () => {
		const user = userEvent.setup();
		await loaded();
		// No second name, colour or logo row in the client app group
		const client = document.getElementById('client-app')!;
		expect(within(client).queryByLabelText('client_branding.company_name')).toBeNull();
		expect(within(client).queryByLabelText('client_branding.accent_color', { selector: 'input' })).toBeNull();
		expect(within(client).queryByLabelText('client_branding.logo')).toBeNull();

		const name = screen.getByLabelText('branding.app_name');
		await user.clear(name);
		await user.type(name, 'Nordlicht Support');
		const accent = screen.getByLabelText('client_branding.accent_color', {
			selector: 'input:not([type=color])'
		});
		await fireEvent.input(accent, { target: { value: '#0f766e' } });
		await save(user);
		expect(vi.mocked(settingsApi.saveBranding).mock.calls[0]![0]).toMatchObject({
			app_name: 'Nordlicht Support',
			colors: { accent_blue: '#0f766e' }
		});
		expect(vi.mocked(clientApi.saveClientBranding).mock.calls[0]![0]).toMatchObject({
			company_name: 'Nordlicht Support',
			accent_color: '#0f766e',
			// the client's logo stays as it is
			logo: { mime: 'image/png', data_base64: 'b2xk' }
		});
	}, 20_000);

	test("a save of other fields sends the client app its own name back, not the console's", async () => {
		const user = userEvent.setup();
		vi.mocked(clientApi.getClientBranding).mockResolvedValueOnce({
			company_name: 'Old Client Name',
			support_contact: '',
			phone: '',
			email: '',
			website: '',
			accent_color: '#4f6ef7',
			logo: null,
			revision: '1'
		});
		render(BrandingTab);
		await vi.waitFor(() =>
			expect(document.querySelector('.branding-form[aria-busy="false"]')).not.toBeNull()
		);
		await screen.findByLabelText('client_branding.support_contact');
		// The page says the clients show another name until a name is saved here
		await vi.waitFor(() =>
			expect(document.getElementById('brand-name-client')).toHaveTextContent('Old Client Name')
		);
		expect(document.getElementById('brand-accent-client')).toHaveTextContent('#4f6ef7');
		await user.type(screen.getByLabelText('client_branding.phone'), '+49 40 5555');
		await save(user);
		expect(vi.mocked(clientApi.saveClientBranding).mock.calls[0]![0]).toMatchObject({
			company_name: 'Old Client Name',
			accent_color: '#4f6ef7',
			phone: '+49 40 5555'
		});
		expect(settingsApi.saveBranding).not.toHaveBeenCalled();
	}, 20_000);

	test('a new logo that fits the client is its logo too', async () => {
		const user = userEvent.setup();
		await loaded();
		await pick('branding.logo_image_upload', new File(['png!'], 'logo.png', { type: 'image/png' }));
		expect(document.getElementById('logo-client-unfit')).toBeNull();
		await save(user);
		expect(settingsApi.uploadLogo).toHaveBeenCalledWith(expect.any(File), 'logo_url');
		expect(vi.mocked(settingsApi.saveBranding).mock.calls[0]![0]).toMatchObject({
			logo_url: '/uploads/logo_url-new.png'
		});
		expect(vi.mocked(clientApi.saveClientBranding).mock.calls[0]![0]).toMatchObject({
			logo: { mime: 'image/png', data_base64: btoa('png!') }
		});
	}, 20_000);

	test('a logo the client cannot take leaves the client its logo, and the row says so', async () => {
		const user = userEvent.setup();
		await loaded();
		for (const file of [
			new File(['<svg/>'], 'logo.svg', { type: 'image/svg+xml' }),
			new File(['gif'], 'logo.gif', { type: 'image/gif' }),
			new File([new Uint8Array(512 * 1024 + 1)], 'big.png', { type: 'image/png' })
		]) {
			await pick('branding.logo_image_upload', file);
			expect(document.getElementById('logo-client-unfit'), file.name).toHaveTextContent(
				'branding.client_logo_unfit'
			);
		}
		await save(user);
		expect(settingsApi.saveBranding).toHaveBeenCalledTimes(1);
		// Nothing of the client app changed: it is not saved
		expect(clientApi.saveClientBranding).not.toHaveBeenCalled();
	}, 20_000);
});

describe('the pictures beside the logo', () => {
	test('each waits for Save and uploads for its own setting, with its own file types', async () => {
		const user = userEvent.setup();
		await loaded();
		await pick('branding.logo_dark', new File(['d'], 'dark.png', { type: 'image/png' }));
		await pick('branding.icon', new File(['i'], 'icon.svg', { type: 'image/svg+xml' }));
		await pick('branding.mail_logo', new File(['m'], 'mail.webp', { type: 'image/webp' }));
		// A WebP is no logo for mails: refused at its row, nothing waits
		expect(document.getElementById('mail-logo-error')).toHaveTextContent('JPEG');
		expect(screen.getByLabelText('branding.icon', { selector: 'input[type=file]' })).toHaveAttribute(
			'accept',
			'image/png,image/svg+xml'
		);
		expect(settingsApi.uploadLogo).not.toHaveBeenCalled();
		await save(user);
		expect(
			vi
				.mocked(settingsApi.uploadLogo)
				.mock.calls.map((c) => c[1])
				.sort()
		).toEqual(['icon_url', 'logo_dark_url']);
		expect(vi.mocked(settingsApi.saveBranding).mock.calls[0]![0]).toMatchObject({
			logo_dark_url: '/uploads/logo_dark_url-new.png',
			icon_url: '/uploads/icon_url-new.png',
			mail_logo_url: ''
		});
	}, 20_000);
});

describe('the switches of the "Powered by NeoDesk" badge', () => {
	test('are not shown while the server may not hide the badge', async () => {
		await loaded();
		expect(document.getElementById('show-powered')).toBeNull();
		expect(document.getElementById('agent-show-powered')).toBeNull();
		expect(screen.queryByText('branding.show_powered')).toBeNull();
		expect(screen.queryByText('branding.companion_page_show_powered')).toBeNull();
	}, 20_000);

	test('are shown and work on a server that may hide it', async () => {
		const user = userEvent.setup();
		vi.mocked(settingsApi.getBranding).mockImplementation(async () => answer({ can_hide_powered_by: true }));
		await loaded();
		await vi.waitFor(() => expect(document.getElementById('show-powered')).not.toBeNull());
		expect(document.getElementById('agent-show-powered')).not.toBeNull();
		await user.click(screen.getByLabelText('branding.show_powered'));
		await user.click(screen.getByLabelText('branding.companion_page_show_powered'));
		await save(user);
		expect(vi.mocked(settingsApi.saveBranding).mock.calls[0]![0]).toMatchObject({
			show_powered_by: 'false',
			agent_show_powered_by: 'false'
		});
	}, 20_000);
});
