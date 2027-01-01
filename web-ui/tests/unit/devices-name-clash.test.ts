/**
 * A folder and a device group with the same name are hard to tell apart:
 * the folder dialog warns when a device group has the name already, the
 * group sheet when a folder has it. Saving stays allowed.
 */
import fs from 'node:fs';
import path from 'node:path';
import { cleanup, render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterAll, afterEach, beforeAll, describe, expect, test, vi } from 'vitest';
import { setStrings } from '#lib/i18n/i18n.svelte.ts';
import { session } from '../../src/lib/state/session.svelte.ts';
import { nameTaken } from '../../src/lib/devices/model.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));
vi.mock('#lib/api/users.ts', async (orig) => ({
	...(await orig<typeof import('../../src/lib/api/users.ts')>()),
	listUserGroups: vi.fn(async () => [])
}));
vi.mock('#lib/api/sites.ts', async (orig) => ({
	...(await orig<typeof import('../../src/lib/api/sites.ts')>()),
	listSites: vi.fn(async () => ({ sites: [] }))
}));
vi.mock('#lib/api/deviceFields.ts', async (orig) => ({
	...(await orig<typeof import('../../src/lib/api/deviceFields.ts')>()),
	listFields: vi.fn(async () => ({ fields: [] }))
}));
vi.mock('#lib/api/devices.ts', async (orig) => ({
	...(await orig<typeof import('../../src/lib/api/devices.ts')>()),
	createFolder: vi.fn(async () => ({ id: 7 })),
	saveDeviceGroup: vi.fn(async () => ({}))
}));
vi.setConfig({ testTimeout: 60_000 });

import * as devicesApi from '#lib/api/devices.ts';

const langDir = path.resolve(__dirname, '../../../neodesk-server/console/static/files/lang');
const en = JSON.parse(fs.readFileSync(path.join(langDir, 'en.json'), 'utf8')) as Record<
	string,
	Record<string, string>
>;

beforeAll(() => {
	setStrings('en', 'ltr', en as never);
	session.permissions = ['device.edit'];
});
afterAll(() => {
	setStrings('en', 'ltr', {} as never);
	session.permissions = [];
});
afterEach(() => cleanup());

describe('nameTaken', () => {
	test('the same name, ignoring case and the spaces around it', () => {
		expect(nameTaken('Lab', ['Office', 'lab'])).toBe(true);
		expect(nameTaken('  LAB ', ['lab'])).toBe(true);
		expect(nameTaken('Labs', ['lab'])).toBe(false);
		expect(nameTaken('', [''])).toBe(false);
		expect(nameTaken('Lab', [])).toBe(false);
	});
});

describe('the folder dialog', () => {
	test("warns while the name is a device group's, and still saves", async () => {
		const FolderDialog = (await import('../../src/routes/(console)/devices/FolderDialog.svelte')).default;
		const onsaved = vi.fn();
		render(FolderDialog, { folder: null, groupNames: ['Office', 'Lab'], onclose: () => {}, onsaved });
		const name = await screen.findByLabelText(en.folders!.name!);
		const warning = en.folders!.name_used_by_group!;
		await userEvent.type(name, 'Labs');
		expect(screen.queryByText(warning)).toBeNull();
		await userEvent.clear(name);
		await userEvent.type(name, 'lab');
		expect(await screen.findByText(warning)).toBeVisible();
		await userEvent.click(screen.getByRole('button', { name: en.actions!.save! }));
		await vi.waitFor(() => expect(onsaved).toHaveBeenCalled());
		expect(devicesApi.createFolder).toHaveBeenCalledWith(expect.objectContaining({ name: 'lab' }));
	});
});

describe('the group sheet', () => {
	test("warns while the name is a folder's", async () => {
		const GroupSheet = (await import('../../src/routes/(console)/devices/GroupSheet.svelte')).default;
		render(GroupSheet, {
			group: null,
			tags: [],
			folderNames: ['Office'],
			onclose: () => {},
			onsaved: () => {}
		});
		const name = await screen.findByLabelText(en.devices!.group_name!);
		const warning = en.devices!.group_name_used_by_folder!;
		await userEvent.type(name, 'Offices');
		expect(screen.queryByText(warning)).toBeNull();
		await userEvent.clear(name);
		await userEvent.type(name, ' office');
		expect(await screen.findByText(warning)).toBeVisible();
	});
});
