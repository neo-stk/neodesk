/**
 * Settings › Branding on the settings pattern (PATTERN.md): one save bar
 * for the whole tab, the client app's fields too; a logo file waits for
 * Save like any change. The mode and the fields both stores share are in
 * branding-mode.test.ts.
 */
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';

vi.mock('#lib/api/settings.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/settings.ts')>()),
	getBranding: vi.fn(async () => ({
		data: { app_name: 'Desk', logo_type: 'image', logo_url: '/uploads/old.png', login_promo_mode: 'classic' },
		readability: null,
		mode: 'custom',
		can_hide_powered_by: false
	})),
	listBackgrounds: vi.fn(async () => []),
	listLocalFonts: vi.fn(async () => []),
	listProfiles: vi.fn(async () => []),
	listThemes: vi.fn(async () => []),
	saveBranding: vi.fn(async (body: Record<string, unknown>) => ({ data: body, readability: null })),
	uploadLogo: vi.fn(async () => '/uploads/new-logo.png')
}));
vi.mock('#lib/api/clientBranding.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/clientBranding.ts')>()),
	getClientBranding: vi.fn(async () => ({
		company_name: 'Acme',
		support_contact: '',
		phone: '',
		email: '',
		website: '',
		accent_color: '#4f6ef7',
		logo: null,
		revision: ''
	})),
	saveClientBranding: vi.fn(async (b: Record<string, unknown>) => ({
		...b,
		logo: null,
		revision: '1764115200000'
	}))
}));

import * as settingsApi from '../../../src/lib/api/settings.ts';
import * as clientApi from '../../../src/lib/api/clientBranding.ts';
import BrandingTab from '../../../src/lib/settings/tabs/BrandingTab.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';

beforeEach(() => {
	session.isSuperAdmin = true;
	vi.mocked(settingsApi.saveBranding).mockClear();
	vi.mocked(settingsApi.uploadLogo).mockClear();
	vi.mocked(clientApi.saveClientBranding).mockClear();
});

afterEach(() => {
	cleanup();
	session.isSuperAdmin = false;
});

/** Pick a file: a writable files list, as the picker sets it back, which jsdom's getter refuses */
async function pick(file: File) {
	const picker = screen.getByLabelText('branding.logo_image_upload') as HTMLInputElement;
	Object.defineProperty(picker, 'files', { value: [file], writable: true, configurable: true });
	await fireEvent.change(picker);
}

async function loaded() {
	render(BrandingTab);
	await vi.waitFor(() => expect(document.querySelector('.branding-form[aria-busy="false"]')).not.toBeNull());
	await screen.findByLabelText('client_branding.support_contact');
	await vi.waitFor(() => expect(screen.getByLabelText('branding.app_name')).toHaveValue('Desk'));
	await vi.waitFor(() =>
		expect(screen.getByRole('region', { name: 'Client app preview' })).toHaveTextContent('Acme')
	);
}

describe('Settings › Branding', () => {
	test('never saved: the client app says its values are the ones clients use, not "Not saved yet"', async () => {
		await loaded();
		const group = document.getElementById('client-app')!;
		expect(group).not.toHaveTextContent('client_branding.never_saved');
		expect(group).toHaveTextContent(
			'Nothing saved here yet: clients show the values below until you save your own.'
		);
	}, 20_000);

	test('the client app preview sits in the side column next to the fields and follows them', async () => {
		const user = userEvent.setup();
		await loaded();
		const side = screen.getByRole('complementary', { name: 'Console preview' });
		const preview = within(side).getByRole('region', { name: 'Client app preview' });
		// the product name is the client app's name too, once it is changed
		const name = screen.getByLabelText('branding.app_name');
		await user.clear(name);
		await user.type(name, 'Acme Ltd');
		expect(preview).toHaveTextContent('Acme Ltd');
		const support = screen.getByLabelText('client_branding.support_contact');
		await user.type(support, 'Call us');
		expect(preview).toHaveTextContent('Call us');
		// Below 1200 px it stays at the end of the client app group (CSS shows one of the two)
		expect(document.querySelector('#client-app .cb-preview-part.is-group')).toHaveTextContent('Acme Ltd');
		expect(document.querySelector('.branding-tab')).toHaveClass('side-rows', 'side-sticky');
		expect(document.body).not.toHaveTextContent('settings.appearance.save_effect');
	}, 20_000);

	test('one save bar lists the name and the client app change, and one Save sends both', async () => {
		const user = userEvent.setup();
		await loaded();
		const name = screen.getByLabelText('branding.app_name');
		await user.clear(name);
		await user.type(name, 'Help desk');
		const phone = screen.getByLabelText('client_branding.phone');
		await user.type(phone, '+49 30 1234');
		const bar = screen.getByRole('region', { name: 'Unsaved changes' });
		expect(bar).toHaveTextContent('2 unsaved changes');
		expect(bar).toHaveTextContent('branding.app_name: Desk → Help desk');
		expect(bar).toHaveTextContent('+49 30 1234');
		await user.click(within(bar).getByRole('button', { name: 'Save changes' }));
		await vi.waitFor(() => expect(clientApi.saveClientBranding).toHaveBeenCalledTimes(1));
		expect(vi.mocked(settingsApi.saveBranding).mock.calls[0]![0]).toMatchObject({ app_name: 'Help desk' });
		expect(vi.mocked(clientApi.saveClientBranding).mock.calls[0]![0]).toMatchObject({
			company_name: 'Help desk',
			phone: '+49 30 1234'
		});
		await vi.waitFor(() => expect(screen.queryByRole('region', { name: 'Unsaved changes' })).toBeNull());
	}, 20_000);

	test('a picked logo is a change that Save uploads; Discard drops it', async () => {
		const user = userEvent.setup();
		await loaded();
		const file = new File(['<svg/>'], 'logo.png', { type: 'image/png' });
		await pick(file);
		const bar = screen.getByRole('region', { name: 'Unsaved changes' });
		expect(bar).toHaveTextContent('logo.png');
		expect(settingsApi.uploadLogo).not.toHaveBeenCalled();
		await user.click(within(bar).getByRole('button', { name: 'Discard' }));
		expect(screen.queryByRole('region', { name: 'Unsaved changes' })).toBeNull();

		await pick(file);
		await user.click(screen.getByRole('button', { name: 'Save changes' }));
		await vi.waitFor(() => expect(settingsApi.saveBranding).toHaveBeenCalledTimes(1));
		expect(settingsApi.uploadLogo).toHaveBeenCalledTimes(1);
		expect(vi.mocked(settingsApi.saveBranding).mock.calls[0]![0]).toMatchObject({
			logo_url: '/uploads/new-logo.png'
		});
	}, 20_000);

	test('an accent that is no colour is refused at its row and nothing is sent', async () => {
		const user = userEvent.setup();
		await loaded();
		const accent = screen.getByLabelText('client_branding.accent_color', {
			selector: 'input:not([type=color])'
		});
		await fireEvent.input(accent, { target: { value: 'blue' } });
		await user.click(screen.getByRole('button', { name: 'Save changes' }));
		await vi.waitFor(() =>
			expect(document.getElementById('brand-accent-error')).toHaveTextContent(
				'settings.appearance.refused_color'
			)
		);
		expect(settingsApi.saveBranding).not.toHaveBeenCalled();
		expect(clientApi.saveClientBranding).not.toHaveBeenCalled();
	}, 20_000);
});
