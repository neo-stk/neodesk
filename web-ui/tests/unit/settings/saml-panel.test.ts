/**
 * Settings › Single sign-on › SAML and Password sign-in: the addresses to
 * give the identity provider; a warning without HTTPS; metadata imported
 * from an address (sent only when it changed) or from a file (its text
 * sent); the test sign-in goes to the server's test address and its
 * result shows the attributes; the password switch shows the way back in
 * (the server command) before it is turned off, says why it can't be
 * turned off yet, and asks before it turns it off.
 */
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { serve } from './serve.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p }));
const dialogs = vi.hoisted(() => ({ confirm: vi.fn(async (_o: { message: string }) => true) }));
vi.mock('#lib/ui/dialogs.svelte.ts', () => ({ confirm: dialogs.confirm, prompt: vi.fn() }));

import PasswordSignInPanel from '../../../src/lib/settings/PasswordSignInPanel.svelte';
import SamlPanel from '../../../src/lib/settings/SamlPanel.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';

const SAML = '/api/settings/saml';
const ROLES = [
	{ value: 'viewer', label: 'viewer' },
	{ value: 'operator', label: 'operator' }
];

const settings = (o: Record<string, unknown> = {}) => ({
	enabled: false,
	display_name: '',
	metadata_url: '',
	attr_username: '',
	attr_email: 'email',
	attr_name: 'displayName',
	attr_groups: 'groups',
	default_role: 'viewer',
	group_role_map: '',
	allow_signup: false,
	idp: null,
	console: {
		entity_id: 'https://console.example.com/api/auth/saml/metadata',
		acs_url: 'https://console.example.com/api/auth/saml/acs',
		metadata_url: 'https://console.example.com/api/auth/saml/metadata'
	},
	https: true,
	...o
});

const IDP = {
	entity_id: 'https://idp.example.com/metadata',
	sso_url: 'https://idp.example.com/sso',
	certificates: [{ subject: 'CN=idp.example.com', not_after: '2125-01-01T00:00:00Z' }]
};

beforeEach(() => {
	session.permissions = ['server.config'];
	session.isSuperAdmin = true;
	dialogs.confirm.mockClear();
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	session.permissions = [];
	session.isSuperAdmin = false;
});

describe('SAML', () => {
	test('the console addresses, and a warning only without HTTPS', async () => {
		serve({ [`GET ${SAML}`]: settings({ https: false }), [`GET ${SAML}/test`]: null });
		render(SamlPanel, { roles: ROLES });
		expect(await screen.findByText('settings.saml_needs_https')).toBeVisible();
		const box = document.getElementById('saml-console')!;
		expect(within(box).getByText('https://console.example.com/api/auth/saml/acs')).toBeVisible();
		expect(screen.getByText('settings.saml_no_metadata')).toBeVisible();
		// Without metadata there is nothing to test
		expect(screen.getByRole('button', { name: 'settings.saml_test' })).toBeDisabled();
		cleanup();
		serve({ [`GET ${SAML}`]: settings(), [`GET ${SAML}/test`]: null });
		render(SamlPanel, { roles: ROLES });
		await screen.findByText('https://console.example.com/api/auth/saml/acs');
		expect(screen.queryByText('settings.saml_needs_https')).toBeNull();
	});

	test('says where the addresses come from, links the Console address and warns when it differs (#692)', async () => {
		const from = (o: Record<string, unknown>) => {
			cleanup();
			serve({ [`GET ${SAML}`]: settings(o), [`GET ${SAML}/test`]: null });
			render(SamlPanel, { roles: ROLES });
		};
		from({
			console_url: 'http://10.10.10.74:5000',
			console_from: 'oidc_panel_url',
			public_url: 'https://desk.example.com',
			public_from: 'PANEL_PUBLIC_URL'
		});
		const link = await screen.findByRole('link', { name: 'settings.oidc_panel_url' });
		expect(link).toHaveAttribute('href', '#oidc-panel-url');
		expect(document.getElementById('saml-console-from')).toHaveTextContent(
			'settings.saml_console_from_setting'
		);
		expect(screen.getByText('settings.saml_console_differs')).toBeVisible();

		from({
			console_url: 'https://desk.example.com',
			console_from: 'oidc_panel_url',
			public_url: 'https://desk.example.com',
			public_from: 'PANEL_PUBLIC_URL'
		});
		await screen.findByRole('link', { name: 'settings.oidc_panel_url' });
		expect(screen.queryByText('settings.saml_console_differs')).toBeNull();

		from({ console_url: 'https://desk.example.com', console_from: 'PANEL_PUBLIC_URL' });
		expect(await screen.findByText('settings.saml_console_from_env')).toBeVisible();
		expect(screen.queryByRole('link', { name: 'settings.oidc_panel_url' })).toBeNull();

		from({ console_url: 'http://10.0.0.5:3375', console_from: 'request' });
		expect(await screen.findByText('settings.saml_console_from_request')).toBeVisible();
	});

	test('metadata from an address is sent when it changed, the mapping as for OIDC', async () => {
		const server = serve({
			[`GET ${SAML}`]: settings({ metadata_url: 'https://idp.example.com/metadata', idp: IDP }),
			[`GET ${SAML}/test`]: null
		});
		const user = userEvent.setup();
		render(SamlPanel, { roles: ROLES });
		const url = await screen.findByRole('textbox', { name: 'settings.saml_metadata_url_field' });
		expect(screen.getByText('https://idp.example.com/sso')).toBeVisible();
		await user.click(screen.getByRole('button', { name: 'actions.save' }));
		await screen.findByText('settings.saml_saved');
		expect(server.sent('PUT', SAML)[0]).not.toHaveProperty('metadata_url');
		await user.clear(url);
		await user.type(url, 'https://idp.example.com/other');
		await user.click(screen.getByRole('checkbox', { name: 'settings.saml_enabled' }));
		await user.click(screen.getByRole('button', { name: 'actions.save' }));
		await vi.waitFor(() => expect(server.sent('PUT', SAML)).toHaveLength(2));
		expect(server.sent('PUT', SAML)[1]).toMatchObject({
			enabled: true,
			metadata_url: 'https://idp.example.com/other',
			attr_groups: 'groups'
		});
	});

	test('the button icon is sent only when it changed: a picked image, or empty after Remove icon', async () => {
		const stored = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUg==';
		const server = serve({ [`GET ${SAML}`]: settings({ button_icon: stored }), [`GET ${SAML}/test`]: null });
		const user = userEvent.setup();
		render(SamlPanel, { roles: ROLES });
		await screen.findByText('https://console.example.com/api/auth/saml/acs');
		const box = document.getElementById('saml-button-icon')!.closest('.form-group')!;
		expect(box.querySelector('img')).toHaveAttribute('src', stored);
		await user.click(screen.getByRole('button', { name: 'actions.save' }));
		await vi.waitFor(() => expect(server.sent('PUT', SAML)).toHaveLength(1));
		expect(server.sent('PUT', SAML)[0]).not.toHaveProperty('button_icon');

		const input = screen.getByLabelText<HTMLInputElement>('settings.sso.button_icon');
		const svg = '<svg xmlns="http://www.w3.org/2000/svg"/>';
		Object.defineProperty(input, 'files', {
			value: [new File([svg], 'mark.svg')],
			writable: true,
			configurable: true
		});
		await fireEvent.change(input);
		await vi.waitFor(() =>
			expect(box.querySelector('img')).toHaveAttribute('src', 'data:image/svg+xml;base64,' + btoa(svg))
		);
		await user.click(screen.getByRole('button', { name: 'actions.save' }));
		await vi.waitFor(() => expect(server.sent('PUT', SAML)).toHaveLength(2));
		expect(server.sent('PUT', SAML)[1]).toMatchObject({
			button_icon: 'data:image/svg+xml;base64,' + btoa(svg)
		});

		await user.click(screen.getByRole('button', { name: /Remove icon|settings\.sso\.button_icon_remove/ }));
		await user.click(screen.getByRole('button', { name: 'actions.save' }));
		await vi.waitFor(() => expect(server.sent('PUT', SAML)).toHaveLength(3));
		expect(server.sent('PUT', SAML)[2]).toMatchObject({ button_icon: '' });
	});

	test('a metadata file is read and its text sent', async () => {
		const server = serve({ [`GET ${SAML}`]: settings(), [`GET ${SAML}/test`]: null });
		const user = userEvent.setup();
		render(SamlPanel, { roles: ROLES });
		await screen.findByText('https://console.example.com/api/auth/saml/acs');
		await user.click(screen.getByRole('radio', { name: 'settings.saml_metadata_from_file' }));
		const input = screen.getByLabelText('settings.saml_metadata_file') as HTMLInputElement;
		await user.upload(input, new File(['<EntityDescriptor/>'], 'idp.xml', { type: 'application/xml' }));
		await screen.findByText('idp.xml');
		await user.click(screen.getByRole('button', { name: 'actions.save' }));
		await vi.waitFor(() => expect(server.sent('PUT', SAML)).toHaveLength(1));
		expect(server.sent('PUT', SAML)[0]).toMatchObject({ metadata_xml: '<EntityDescriptor/>' });
		expect(server.sent('PUT', SAML)[0]).not.toHaveProperty('metadata_url');
	});

	test('the test goes to the server, and its result shows what the identity provider sent', async () => {
		serve({
			[`GET ${SAML}`]: settings({ idp: IDP }),
			[`GET ${SAML}/test`]: {
				ok: true,
				at: new Date().toISOString(),
				identity: {
					name_id: 'ada@example.com',
					username: 'ada',
					email: 'ada@example.com',
					display_name: 'Ada',
					groups: ['staff'],
					role: 'operator',
					role_from_map: true,
					attributes: { memberOf: ['staff', 'helpdesk'] },
					issuer: 'https://idp.example.com/metadata'
				}
			}
		});
		const go = vi.fn();
		const user = userEvent.setup();
		render(SamlPanel, { roles: ROLES, go });
		const table = await screen.findByRole('table', { name: 'settings.saml_test_attributes' });
		expect(within(table).getByRole('rowheader', { name: 'memberOf' })).toBeVisible();
		expect(within(table).getByText('staff, helpdesk')).toBeVisible();
		await user.click(screen.getByRole('button', { name: 'settings.saml_test' }));
		expect(go).toHaveBeenCalledWith('/api/auth/saml/test');
	});

	test('a certificate the metadata names twice does not stop the panel', async () => {
		const idp = { ...IDP, certificates: [...IDP.certificates, ...IDP.certificates] };
		serve({ [`GET ${SAML}`]: settings({ idp }), [`GET ${SAML}/test`]: null });
		render(SamlPanel, { roles: ROLES });
		expect(await screen.findAllByText('settings.saml_idp_certificate')).toHaveLength(2);
	});

	test('a result that cannot be read is an error, not "No test yet"', async () => {
		serve({ [`GET ${SAML}`]: settings({ idp: IDP }) });
		render(SamlPanel, { roles: ROLES });
		const box = await vi.waitFor(() => {
			const found = document.getElementById('saml-test');
			expect(found?.querySelector('button')).toBeTruthy();
			return found!;
		});
		expect(within(box).queryByText('settings.saml_test_none')).toBeNull();
		expect(screen.getByText('https://idp.example.com/sso')).toBeVisible();
	});

	test('a failed test says why', async () => {
		serve({
			[`GET ${SAML}`]: settings({ idp: IDP }),
			[`GET ${SAML}/test`]: { ok: false, at: new Date().toISOString(), error: 'the assertion is not signed' }
		});
		render(SamlPanel, { roles: ROLES });
		expect(await screen.findByText('settings.saml_test_failed')).toBeVisible();
	});
});

describe('Password sign-in', () => {
	const PW = '/api/settings/password-signin';

	test('the way back in is shown before the switch, and the reason it is not open yet', async () => {
		const server = serve({ [`GET ${PW}`]: { off: false, may_turn_off: false, why: 'no_test' } });
		render(PasswordSignInPanel);
		expect(await screen.findByText('settings.saml_password_way_back')).toBeVisible();
		expect(screen.getByText('neodesk-server password-sign-in on')).toBeVisible();
		expect(screen.getByText('settings.saml_password_off_no_test')).toBeVisible();
		expect(screen.getByRole('button', { name: 'settings.saml_password_off_button' })).toBeDisabled();
		expect(server.sent('PUT', PW)).toHaveLength(0);
	});

	test('turning it off asks first, with the command, and a no sends nothing', async () => {
		const server = serve({ [`GET ${PW}`]: { off: false, may_turn_off: true } });
		const user = userEvent.setup();
		render(PasswordSignInPanel);
		const button = await screen.findByRole('button', { name: 'settings.saml_password_off_button' });
		dialogs.confirm.mockResolvedValueOnce(false);
		await user.click(button);
		expect(dialogs.confirm).toHaveBeenCalledTimes(1);
		expect(dialogs.confirm.mock.calls[0]?.[0]?.message).toBe('settings.saml_password_off_confirm');
		expect(server.sent('PUT', PW)).toHaveLength(0);
		await user.click(button);
		await vi.waitFor(() => expect(server.sent('PUT', PW)).toEqual([{ off: true }]));
	});

	test('while it is off, it turns back on without asking', async () => {
		const server = serve({ [`GET ${PW}`]: { off: true, may_turn_off: true } });
		const user = userEvent.setup();
		render(PasswordSignInPanel);
		await user.click(await screen.findByRole('button', { name: 'settings.saml_password_on_button' }));
		await vi.waitFor(() => expect(server.sent('PUT', PW)).toEqual([{ off: false }]));
		expect(dialogs.confirm).not.toHaveBeenCalled();
	});
});
