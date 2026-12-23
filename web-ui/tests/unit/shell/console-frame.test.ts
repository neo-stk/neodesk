/**
 * NeoDesk's console in the kit's frame (shell/Console.svelte and
 * kit-host.ts): the server's areas Support, Manage and Settings on the
 * rail, the open area's entries with their counts, Quick support in the
 * top bars, NeoDesk's items in the account menu and its links in Help,
 * "Powered by NeoDesk" under the entries, the entry title with its tabs
 * above a page, and the page that takes the whole window on a remote
 * session. How the frame draws them is the kit's and tested there.
 */
import { cleanup, render, screen, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { createRawSnippet } from 'svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import adminNav from '../../fixtures/nav-admin.json';
import type { NavArea } from '../../../src/lib/api/console.ts';
import { setStrings } from '#lib/i18n/i18n.svelte.ts';
import { session, type User } from '#lib/state/session.svelte.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p }));
const pageState = {
	url: new URL('http://localhost/devices'),
	route: { id: '/(console)/devices' as string | null },
	error: null as unknown
};
vi.mock('$app/state', () => ({ page: pageState }));
vi.mock('$app/navigation', () => ({
	goto: vi.fn(),
	afterNavigate: () => {},
	beforeNavigate: () => {}
}));
vi.setConfig({ testTimeout: 60_000 });

const nav = adminNav as NavArea[];
const page = createRawSnippet(() => ({
	render: () => '<div class="page"><div class="page-head"><h1>Own title</h1></div></div>'
}));

function signIn(user: Partial<User> = {}, permissions: string[] = ['device.view', 'device.connect']) {
	session.user = { id: 7, username: 'demo_ui_admin', role: 'admin', ...user } as User;
	session.permissions = permissions;
	session.nav = nav;
	session.appName = 'NeoDesk';
}

async function open(path = '/devices', search = '', routeId = '/(console)/devices') {
	pageState.url = new URL(`http://localhost${path}${search}`);
	pageState.route = { id: routeId };
	const Console = (await import('#lib/shell/Console.svelte')).default;
	return render(Console, { children: page });
}

beforeEach(() => {
	signIn();
	vi.stubGlobal('matchMedia', (query: string) => ({
		matches: false,
		media: query,
		addEventListener: () => {},
		removeEventListener: () => {}
	}));
	vi.stubGlobal(
		'fetch',
		vi.fn(async () => Response.json({ success: true, data: { items: [], unread: 0, sessions: [] } }))
	);
});
afterEach(() => {
	cleanup();
	session.user = null;
	session.permissions = [];
	session.nav = [];
	session.raw = null;
	vi.unstubAllGlobals();
});

describe("the rail and the entry list show the server's navigation", () => {
	test('Support, Manage and Settings with the open area marked, and its entries', async () => {
		await open('/devices');
		const [areas] = screen.getAllByRole('navigation', { name: 'shell.areas' });
		expect(
			[...areas!.querySelectorAll<HTMLElement>('.rail-item')].map((a) =>
				a.textContent?.replace(/\s+/g, ' ').trim()
			)
		).toEqual(['support_agent Support', 'tune Manage', 'settings Settings']);
		expect(within(areas!).getByRole('link', { name: 'Support' })).toHaveAttribute('aria-current', 'true');
		const list = screen.getByRole('navigation', { name: 'Support' });
		expect(within(list).getByRole('link', { name: 'Devices' })).toHaveAttribute('aria-current', 'page');
	});

	test('a tab named by ?tab= opens its entry in Settings', async () => {
		await open('/settings', '?tab=ldap');
		const list = screen.getByRole('navigation', { name: 'Settings' });
		expect(within(list).getByRole('link', { name: 'Sign-in' })).toHaveAttribute('aria-current', 'page');
	});

	test('one area: no rail', async () => {
		session.nav = [nav[0]!];
		const view = await open('/devices');
		expect(view.container.querySelector('.rail')).toBeNull();
	});

	test('counts show on Devices and Chat with the words screen readers hear', async () => {
		const { live } = await import('#lib/shell/live-events.svelte.ts');
		const { chat } = await import('#lib/chat/client.svelte.ts');
		live.registrations = 10;
		chat.summary = { support: { unread_conversations: 3 } } as typeof chat.summary;
		try {
			await open('/devices');
			const list = screen.getByRole('navigation', { name: 'Support' });
			const devices = within(list).getByRole('link', { name: /^Devices/ });
			expect(devices).toHaveAttribute('data-badge', '10');
			expect(devices).toHaveAccessibleName(/Devices\s*,\s*10 waiting/);
			const chatLink = within(list).getByRole('link', { name: /^Chat/ });
			expect(chatLink).toHaveAttribute('data-badge', '3');
			expect(chatLink).toHaveAccessibleName(/Chat\s*,\s*chat\.unread_count/);
			expect(within(list).getByRole('link', { name: 'Home' })).not.toHaveAttribute('data-badge');
			// The tab row of Devices counts the waiting ones too
			const tabs = screen.getByRole('navigation', { name: 'Devices' });
			expect(within(tabs).getByRole('link', { name: /Waiting to join/ })).toHaveTextContent('10');
		} finally {
			live.registrations = null;
			chat.summary = {};
		}
	});

	test('"Powered by NeoDesk" links the project beside the version, unless branding turns it off', async () => {
		session.appVersion = '4.0.0';
		const view = await open('/devices');
		const powered = screen.getByRole('link', { name: 'branding.powered_by NeoDesk' });
		expect(powered).toHaveAttribute('href', 'https://github.com/neo-stk/neodesk');
		expect(powered).toHaveAttribute('target', '_blank');
		expect(view.container.querySelector('.area-nav .powered-version')).toHaveTextContent('4.0.0');
		cleanup();
		session.raw = { branding: { show_powered_by: false, footer_text: 'Fernhill IT' } } as typeof session.raw;
		const off = await open('/devices');
		expect(screen.queryByRole('link', { name: 'branding.powered_by NeoDesk' })).toBeNull();
		expect(off.container.querySelector('.area-nav')).toHaveTextContent('Fernhill IT');
	});
});

describe('the top bars', () => {
	test('Quick support for whoever may connect, in words on desktop and as an icon on phones', async () => {
		const view = await open('/devices');
		expect(
			within(view.container.querySelector('.topbar')!).getByRole('button', { name: 'onboard.support.button' })
		).toHaveTextContent('onboard.support.button');
		expect(
			within(view.container.querySelector('.phone-topbar')!).getByRole('button', {
				name: 'onboard.support.button'
			})
		).toBeInTheDocument();
		cleanup();
		signIn({}, ['device.view']);
		await open('/devices');
		expect(screen.queryByRole('button', { name: 'onboard.support.button' })).toBeNull();
	});
});

describe('above the page', () => {
	test("the entry's title and tabs replace the page's own h1", async () => {
		const view = await open('/devices');
		const head = view.container.querySelector('.shell-entry-head')!;
		expect(
			within(head as HTMLElement).getByRole('heading', { level: 1, name: 'Devices' })
		).toBeInTheDocument();
		expect(within(head as HTMLElement).getByRole('link', { name: 'All devices' })).toHaveAttribute(
			'aria-current',
			'page'
		);
	});

	test('a detail page keeps its own h1 and names the document', async () => {
		const view = await open('/users/7', '', '/(console)/users/[id]');
		expect(view.container.querySelector('.shell-entry-head')).toBeNull();
		await vi.waitFor(() => expect(document.title).toBe('Own title - NeoDesk'));
	});

	test('a remote session takes the whole window: the navigation is a drawer', async () => {
		const view = await open('/remote/session/900100001', '', '/(console)/remote/session/[deviceId]');
		expect(view.container.querySelector('.rail')).toBeNull();
		expect(view.container.querySelector('.area-nav')).toBeNull();
		expect(screen.getByRole('button', { name: 'ux35.open_menu' })).toBeInTheDocument();
	});
});

describe('the account menu and Help', () => {
	async function accountMenu() {
		await open('/devices');
		const [button] = document.querySelectorAll<HTMLButtonElement>('.rail .account-icon-btn');
		await userEvent.click(button!);
	}

	test("Signed-in devices opens the list of the account's own sessions; API tokens their part of Your account", async () => {
		await accountMenu();
		expect(screen.getByRole('menuitem', { name: 'api_tokens.title' })).toHaveAttribute(
			'href',
			'/account#api-tokens'
		);
		await userEvent.click(screen.getByRole('menuitem', { name: 'sessions.title' }));
		expect(await screen.findByRole('dialog', { name: 'sessions.title' })).toBeInTheDocument();
	});

	test('an account that may not make API tokens gets no API tokens item', async () => {
		signIn({ role: 'operator' });
		await accountMenu();
		expect(screen.getByRole('menuitem', { name: 'sessions.title' })).toBeInTheDocument();
		expect(screen.queryByRole('menuitem', { name: 'api_tokens.title' })).toBeNull();
	});

	test("the theme is this browser's choice, kept for the boot script", async () => {
		await accountMenu();
		await userEvent.click(screen.getByRole('menuitemradio', { name: 'theme.dark' }));
		await vi.waitFor(() => expect(localStorage.getItem('nd-theme-choice')).toBe('dark'));
		const { setTheme } = await import('#lib/state/theme.svelte.ts');
		setTheme('default');
		localStorage.removeItem('nd-theme-choice');
	});

	test('Help links the documentation, the community on Discord and the accessibility statement', async () => {
		await open('/devices');
		const [help] = screen.getAllByRole('button', { name: 'nav.help' });
		await userEvent.click(help!);
		const discord = await screen.findByRole('link', { name: /help\.panel\.link_discord/ });
		expect(discord).toHaveAttribute('href', 'https://discord.gg/nwERSawufr');
		expect(discord).toHaveAttribute('target', '_blank');
		expect(screen.getByRole('link', { name: /help\.panel\.link_accessibility/ })).toHaveAttribute(
			'href',
			'https://neode.sk/docs/project/accessibility'
		);
		expect(screen.getByRole('link', { name: /nav\.cross_platform/ })).toHaveAttribute(
			'href',
			'/cross-platform'
		);
	});
});

describe('the no-access page', () => {
	test("names the role in the reader's language, a custom or unknown one in words", async () => {
		setStrings('de', 'ltr', {
			errors: { signed_in_as: 'Rolle {role}, angemeldet als {user}.' },
			users: { role_viewer: 'Betrachter' }
		});
		try {
			const NoAccess = (await import('#lib/shell/NoAccess.svelte')).default;
			signIn({ username: 'demo_viewer', role: 'viewer' });
			render(NoAccess);
			expect(screen.getByText(/Rolle Betrachter, angemeldet als/)).toHaveTextContent(
				'Rolle Betrachter, angemeldet als demo_viewer.'
			);
			cleanup();
			signIn({ username: 'demo_viewer', role: 'guest_issuer' });
			render(NoAccess);
			expect(screen.getByText(/Rolle Guest issuer, angemeldet als/)).toBeInTheDocument();
		} finally {
			setStrings('en', 'ltr', {});
		}
	});
});
