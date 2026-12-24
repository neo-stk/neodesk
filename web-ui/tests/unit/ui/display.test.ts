import { fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { setStrings } from '#lib/i18n/i18n.svelte.ts';
import { resetAvatarDirectory } from '../../../src/lib/state/avatars.svelte.ts';
import Avatar from '#lib/ui/Avatar.svelte';
import Platform from '#lib/devices/Platform.svelte';
import User from '#lib/ui/User.svelte';

const toast = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn() }));
vi.mock('#lib/ui/toasts.svelte.ts', () => ({ toast }));

const EN = {
	common: {
		none: 'None',
		on: 'On',
		off: 'Off',
		copied: 'Copied to clipboard',
		copy_value: 'Copy {value}',
		copy_failed: 'Could not copy.'
	},
	actions: { copy: 'Copy', show_value: 'Show', hide_value: 'Hide' },
	time: {
		just_now: 'just now',
		minutes_ago: '{count}m ago',
		hours_ago: '{count}h ago',
		days_ago: '{count}d ago'
	}
};

beforeEach(() => {
	setStrings('en', 'ltr', EN);
	toast.success.mockClear();
	toast.error.mockClear();
});

afterEach(() => {
	vi.useRealTimers();
});

/** Text people type that must stay text */

describe('Platform', () => {
	test('picks the OS mark from the sprite', () => {
		const { container } = render(Platform, { platform: 'Ubuntu 24.04' });
		const svg = container.querySelector('svg.os-icon')!;
		expect(svg).toHaveClass('os-linux');
		expect(svg).toHaveAttribute('aria-hidden', 'true');
		expect(svg.querySelector('use')?.getAttribute('href')).toMatch(/\/img\/os-icons\.svg#linux$/);
		expect(screen.getByText('Ubuntu 24.04')).toBeInTheDocument();
	});
	test('windows and mac get their own marks', () => {
		const win = render(Platform, { platform: 'Windows 11 Pro' });
		expect(win.container.querySelector('svg')).toHaveClass('os-windows');
		const mac = render(Platform, { platform: 'macOS 15.1' });
		expect(mac.container.querySelector('svg')).toHaveClass('os-apple');
	});
	test('an unknown system keeps an empty box of the same size', () => {
		const { container } = render(Platform, { platform: 'Plan 9' });
		expect(container.querySelector('svg')).toBeNull();
		expect(container.querySelector('.os-icon.os-icon-none')).not.toBeNull();
		expect(screen.getByText('Plan 9')).toBeInTheDocument();
	});
});

describe('Avatar', () => {
	test('a user with a picture shows it as a decorative image', () => {
		const { container } = render(Avatar, {
			user: { id: 7, username: 'linus', has_avatar: true, avatar_version: 3 }
		});
		const box = container.querySelector('.avatar')!;
		expect(box).toHaveAttribute('aria-hidden', 'true');
		const img = box.querySelector('img')!;
		expect(img).toHaveAttribute('src', '/api/users/7/avatar?v=3');
		expect(img).toHaveAttribute('alt', '');
	});
	test('a user with only an id takes the picture from the list of who has one', async () => {
		resetAvatarDirectory();
		const fetch = vi.fn((input: string) =>
			Promise.resolve(
				new Response(
					JSON.stringify(
						new URL(input, 'http://localhost').pathname === '/api/users/avatars'
							? { success: true, data: { users: [{ id: 5, username: 'anna', avatar_version: 'v9' }] } }
							: { success: false }
					),
					{ status: 200, headers: { 'Content-Type': 'application/json' } }
				)
			)
		);
		vi.stubGlobal('fetch', fetch);
		try {
			const { container } = render(Avatar, { user: { id: 5, username: 'anna' }, size: 'md' });
			const other = render(Avatar, { user: { id: 6, username: 'bert' } });
			await vi.waitFor(() =>
				expect(container.querySelector('img')).toHaveAttribute('src', '/api/users/5/avatar?v=v9')
			);
			expect(other.container.querySelector('img')).toBeNull();
			expect(other.container.querySelector('.avatar')?.textContent).toBe('BE');
			// Two avatars, one read of the list
			expect(fetch.mock.calls.filter(([u]) => String(u).includes('/api/users/avatars'))).toHaveLength(1);
		} finally {
			vi.unstubAllGlobals();
			resetAvatarDirectory();
		}
	});
	test('a user named only by username takes the picture from the list', async () => {
		resetAvatarDirectory();
		const fetch = vi.fn((input: string) =>
			Promise.resolve(
				new Response(
					JSON.stringify(
						new URL(input, 'http://localhost').pathname === '/api/users/avatars'
							? { success: true, data: { users: [{ id: 5, username: 'anna', avatar_version: 'v9' }] } }
							: { success: false }
					),
					{ status: 200, headers: { 'Content-Type': 'application/json' } }
				)
			)
		);
		vi.stubGlobal('fetch', fetch);
		try {
			const { container } = render(Avatar, { user: { username: 'anna' } });
			const other = render(Avatar, { user: { username: 'bert' } });
			await vi.waitFor(() =>
				expect(container.querySelector('img')).toHaveAttribute('src', '/api/users/5/avatar?v=v9')
			);
			expect(other.container.querySelector('img')).toBeNull();
			expect(other.container.querySelector('.avatar')?.textContent).toBe('BE');
		} finally {
			vi.unstubAllGlobals();
			resetAvatarDirectory();
		}
	});
	test('a plain name never asks the list', () => {
		resetAvatarDirectory();
		const fetch = vi.fn();
		vi.stubGlobal('fetch', fetch);
		try {
			render(Avatar, { user: 'anna' });
			expect(fetch).not.toHaveBeenCalled();
		} finally {
			vi.unstubAllGlobals();
		}
	});
	test('a user that says it has no picture does not ask the list', () => {
		resetAvatarDirectory();
		const fetch = vi.fn();
		vi.stubGlobal('fetch', fetch);
		try {
			render(Avatar, { user: { id: 5, username: 'anna', avatar_version: null } });
			expect(fetch).not.toHaveBeenCalled();
		} finally {
			vi.unstubAllGlobals();
		}
	});
	test('without a picture: initials in the name colour', () => {
		const { container } = render(Avatar, { user: 'Linus Rath', size: 'md' });
		const box = container.querySelector('.avatar')!;
		expect(box.textContent).toBe('LR');
		expect(box).toHaveClass('is-md');
		expect(box.className).toMatch(/\bis-c[1-6]\b/);
		expect(box.querySelector('img')).toBeNull();
	});
	test('a picture that fails to load turns into the initials', async () => {
		const { container } = render(Avatar, { user: 'Linus Rath', picture: '/broken.png' });
		const img = container.querySelector('img')!;
		await fireEvent.error(img);
		const box = container.querySelector('.avatar')!;
		expect(box.querySelector('img')).toBeNull();
		expect(box.textContent).toBe('LR');
		expect(box.className).toMatch(/\bis-c[1-6]\b/);
	});
	test('presence sits on the corner with its label', () => {
		const { container } = render(Avatar, { user: 'Linus', presence: 'busy', presenceLabel: 'Busy' });
		const wrap = container.querySelector('.avatar-presence')!;
		expect(wrap.querySelector('.avatar')).not.toBeNull();
		expect(screen.getByRole('img', { name: 'Busy' })).toHaveClass('presence', 'is-busy');
	});
});

describe('User', () => {
	test('a user object shows display name, else first and last name', () => {
		render(User, { user: { username: 'lr', first_name: 'Linus', last_name: 'Rath' } });
		expect(screen.getByText('Linus Rath')).toHaveClass('user-name');
		expect(document.querySelector('.avatar')).toBeNull();
	});
});
