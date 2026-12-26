/**
 * Settings › Branding, the pictures of the console and of the desktop
 * clients (console/branding/storage.md). The square icon is one row that
 * writes to both stores. A new icon that is a PNG of at most 512 KiB is
 * the desktop client's icon too; any other file leaves the client its
 * icon, and the row says so; Remove picture removes it from the client as
 * well. The client's stored icon has no row of its own and goes back as it
 * is with a save that leaves the icon alone.
 *
 * The clients' logo has no row of its own, so the logo row removes it too.
 * When the logo was a picture and is none any more, the save clears the
 * clients' logo; a save that leaves the logo alone, or gives it a new
 * picture, does not.
 */
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import type { BrandingAnswer } from '../../../src/lib/api/settings.ts';
import type { ClientBranding } from '../../../src/lib/api/clientBranding.ts';

const answer = (over: Partial<BrandingAnswer['data']> = {}): BrandingAnswer => ({
	data: {
		app_name: 'Nordlicht IT',
		logo_type: 'image',
		logo_url: '/uploads/logo-0000000000000001.png',
		login_promo_mode: 'classic',
		colors: { accent_blue: '#c2410c' },
		show_powered_by: 'true',
		agent_show_powered_by: 'true',
		...over
	},
	readability: null,
	mode: 'custom',
	can_hide_powered_by: false
});

const STORED_ICON = { mime: 'image/png', data_base64: 'aWNvbg==' };
const client = (over: Partial<ClientBranding> = {}): ClientBranding => ({
	company_name: 'Nordlicht IT',
	support_contact: '',
	phone: '',
	email: '',
	website: '',
	accent_color: '#c2410c',
	logo: { mime: 'image/png', data_base64: 'b2xk', url: '' },
	icon: STORED_ICON,
	revision: '1764115200000',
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
		mode: 'custom',
		can_hide_powered_by: false
	})),
	uploadLogo: vi.fn(async (_file: File, target = 'logo_url') => `/uploads/${target}-new.png`)
}));
vi.mock('#lib/api/clientBranding.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/clientBranding.ts')>()),
	getClientBranding: vi.fn(async () => client()),
	saveClientBranding: vi.fn(async (b: Record<string, unknown>) => ({ ...b, revision: '1764115300000' }))
}));

import * as settingsApi from '../../../src/lib/api/settings.ts';
import * as clientApi from '../../../src/lib/api/clientBranding.ts';
import BrandingTab from '../../../src/lib/settings/tabs/BrandingTab.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';

beforeEach(() => {
	session.isSuperAdmin = true;
	vi.mocked(settingsApi.getBranding).mockImplementation(async () => answer());
	vi.mocked(clientApi.getClientBranding).mockImplementation(async () => client());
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

async function pickIcon(file: File) {
	const picker = screen.getByLabelText('branding.icon', { selector: 'input[type=file]' }) as HTMLInputElement;
	Object.defineProperty(picker, 'files', { value: [file], writable: true, configurable: true });
	await fireEvent.change(picker);
}

const save = async (user: ReturnType<typeof userEvent.setup>) => {
	await user.click(screen.getByRole('button', { name: 'Save changes' }));
	await vi.waitFor(() => expect(screen.queryByRole('region', { name: 'Unsaved changes' })).toBeNull());
};

const sentToClient = (call = 0) => vi.mocked(clientApi.saveClientBranding).mock.calls[call]![0];
const address = () => screen.getByLabelText('branding.logo_image_url');

describe('the square icon and the desktop client', () => {
	test('a new PNG icon of at most 512 KiB is the client app icon too', async () => {
		const user = userEvent.setup();
		await loaded();
		await pickIcon(new File(['icon!'], 'icon.png', { type: 'image/png' }));
		expect(document.getElementById('brand-icon-note')).toBeNull();
		await save(user);
		expect(settingsApi.uploadLogo).toHaveBeenCalledWith(expect.any(File), 'icon_url');
		expect(vi.mocked(settingsApi.saveBranding).mock.calls[0]![0]).toMatchObject({
			icon_url: '/uploads/icon_url-new.png'
		});
		expect(sentToClient()).toMatchObject({ icon: { mime: 'image/png', data_base64: btoa('icon!') } });
		expect(sentToClient()).not.toHaveProperty('clear_icon');
	}, 20_000);

	test('an SVG or a larger PNG leaves the client its icon, and the row says so', async () => {
		const user = userEvent.setup();
		await loaded();
		for (const file of [
			new File(['<svg/>'], 'icon.svg', { type: 'image/svg+xml' }),
			new File([new Uint8Array(512 * 1024 + 1)], 'big.png', { type: 'image/png' })
		]) {
			await pickIcon(file);
			expect(document.getElementById('brand-icon-note'), file.name).toHaveTextContent(
				'branding.client_icon_unfit'
			);
		}
		await save(user);
		expect(settingsApi.uploadLogo).toHaveBeenCalledWith(expect.any(File), 'icon_url');
		// Nothing of the client app changed: it is not saved
		expect(clientApi.saveClientBranding).not.toHaveBeenCalled();
	}, 20_000);

	test('Remove picture and Save remove the client app icon too', async () => {
		const user = userEvent.setup();
		vi.mocked(settingsApi.getBranding).mockImplementation(async () =>
			answer({ icon_url: '/uploads/logo-00000000000000aa.png' })
		);
		await loaded();
		const row = (document.getElementById('brand-icon')!.closest('.setting-row') ??
			document.getElementById('brand-icon')!.parentElement!) as HTMLElement;
		await user.click(within(row).getByRole('button', { name: 'branding.remove_picture' }));
		await save(user);
		expect(vi.mocked(settingsApi.saveBranding).mock.calls[0]![0]).toMatchObject({ icon_url: '' });
		expect(sentToClient()).toMatchObject({ clear_icon: true });
		expect(sentToClient()).not.toHaveProperty('icon');
	}, 20_000);

	test('a save that leaves the icon alone sends the client its stored icon back', async () => {
		const user = userEvent.setup();
		await loaded();
		await user.type(screen.getByLabelText('client_branding.phone'), '+49 40 5555');
		await save(user);
		expect(sentToClient()).toMatchObject({ phone: '+49 40 5555', icon: STORED_ICON });
		expect(sentToClient()).not.toHaveProperty('clear_icon');
	}, 20_000);
});

describe("the clients' logo goes with the console's", () => {
	test("NeoDesk's own logo again: the clients lose theirs", async () => {
		const user = userEvent.setup();
		await loaded();
		await user.click(screen.getByRole('radio', { name: 'branding.logo_type_default' }));
		await save(user);
		expect(vi.mocked(settingsApi.saveBranding).mock.calls[0]![0]).toMatchObject({ logo_type: 'default' });
		expect(sentToClient()).toMatchObject({ clear_logo: true });
		expect(sentToClient()).not.toHaveProperty('logo');
		// The icon is another picture and stays
		expect(sentToClient()).toMatchObject({ icon: STORED_ICON });
		expect(sentToClient()).not.toHaveProperty('clear_icon');
	}, 20_000);

	test('another picture in its place is no removal', async () => {
		const user = userEvent.setup();
		await loaded();
		await user.clear(address());
		const picker = screen.getByLabelText('branding.logo_image_upload', {
			selector: 'input[type=file]'
		}) as HTMLInputElement;
		Object.defineProperty(picker, 'files', {
			value: [new File(['png!'], 'logo.png', { type: 'image/png' })],
			writable: true,
			configurable: true
		});
		await fireEvent.change(picker);
		await save(user);
		expect(sentToClient()).toMatchObject({ logo: { mime: 'image/png', data_base64: btoa('png!') } });
		expect(sentToClient()).not.toHaveProperty('clear_logo');
	}, 20_000);

	test('a save that leaves the logo alone sends the clients their logo back', async () => {
		const user = userEvent.setup();
		await loaded();
		await user.type(screen.getByLabelText('client_branding.phone'), '+49 40 5555');
		await save(user);
		expect(sentToClient()).toMatchObject({ logo: { mime: 'image/png', data_base64: 'b2xk' } });
		expect(sentToClient()).not.toHaveProperty('clear_logo');
	}, 20_000);

	test('clients without a logo are not saved for it', async () => {
		const user = userEvent.setup();
		vi.mocked(clientApi.getClientBranding).mockImplementation(async () => client({ logo: null }));
		await loaded();
		await user.click(screen.getByRole('radio', { name: 'branding.logo_type_default' }));
		await save(user);
		expect(settingsApi.saveBranding).toHaveBeenCalledTimes(1);
		expect(clientApi.saveClientBranding).not.toHaveBeenCalled();
	}, 20_000);

	test('a logo that was no picture before leaves the clients theirs', async () => {
		const user = userEvent.setup();
		vi.mocked(settingsApi.getBranding).mockImplementation(async () =>
			answer({ logo_type: 'text', logo_text: 'Nordlicht', logo_url: '' })
		);
		await loaded();
		await user.click(screen.getByRole('radio', { name: 'branding.logo_type_default' }));
		await save(user);
		expect(settingsApi.saveBranding).toHaveBeenCalledTimes(1);
		expect(clientApi.saveClientBranding).not.toHaveBeenCalled();
	}, 20_000);

	test('a removal the clients did not get stays unsaved, and the next Save sends it', async () => {
		const user = userEvent.setup();
		vi.mocked(clientApi.saveClientBranding).mockImplementationOnce(async () => {
			throw new Error('502');
		});
		await loaded();
		await user.click(screen.getByRole('radio', { name: 'branding.logo_type_default' }));
		await user.click(screen.getByRole('button', { name: 'Save changes' }));
		await vi.waitFor(() => expect(clientApi.saveClientBranding).toHaveBeenCalledTimes(1));
		const bar = await screen.findByRole('region', { name: 'Unsaved changes' });
		await vi.waitFor(() => expect(bar).toHaveTextContent('client_branding.logo'));
		await save(user);
		expect(clientApi.saveClientBranding).toHaveBeenCalledTimes(2);
		expect(sentToClient(1)).toMatchObject({ clear_logo: true });
		// The appearance is not sent a second time
		expect(settingsApi.saveBranding).toHaveBeenCalledTimes(1);
	}, 20_000);
});
