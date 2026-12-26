import { afterEach, describe, expect, test, vi } from 'vitest';
import {
	getDefaultRules,
	getDeviceRules,
	saveDefaultRules,
	useDefaultRule
} from '../../../src/lib/api/resourceControl.ts';
import { defaultRulesBody, rcValuesFrom } from '../../../src/lib/rules/resourceControl.ts';

function reply(status: number, body: unknown) {
	return Response.json(body, { status });
}

afterEach(() => vi.unstubAllGlobals());

describe('a device rules answer (#384)', () => {
	test('policy null is no rules, so the sheet says none are saved', async () => {
		vi.stubGlobal(
			'fetch',
			vi.fn(async () => reply(200, { device_id: 'PC1', policy: null, sources: {}, updated_at: '' }))
		);
		expect((await getDeviceRules('PC1')).rules).toBeNull();
	});

	test('the rules under policy are the ones the editor shows', async () => {
		vi.stubGlobal(
			'fetch',
			vi.fn(async () =>
				reply(200, {
					device_id: 'PC1',
					policy: { usb: { storage_policy: 'blocked', whitelist: [], audit_log: false } },
					sources: { usb: 'default' },
					updated_at: '2026-12-02T10:00:00Z'
				})
			)
		);
		const { rules, sources } = await getDeviceRules('PC1');
		expect(rules).not.toBeNull();
		expect(sources).toEqual({ usb: 'default' });
		expect(rcValuesFrom(rules).usb).toEqual({ storage_policy: 'blocked', whitelist: [], audit_log: false });
	});

	test("the device's reports come along by kind, with the reason it gave (#546)", async () => {
		vi.stubGlobal(
			'fetch',
			vi.fn(async () =>
				reply(200, {
					device_id: 'PC1',
					policy: { usb: { storage_policy: 'blocked' }, disks: { encryption_required: true } },
					sources: { usb: 'device', disks: 'device' },
					updated_at: '2026-12-03T10:00:00Z',
					reports: {
						usb: { state: 'unsupported', detail: 'The system runs from a USB drive' },
						disks: { state: 'noncompliant' },
						optical: { detail: 'no state' },
						quotas: 'compliant'
					}
				})
			)
		);
		const { reports } = await getDeviceRules('PC1');
		expect(reports).toEqual({
			usb: { state: 'unsupported', detail: 'The system runs from a USB drive' },
			disks: { state: 'noncompliant', detail: '' }
		});
	});

	test('a device the server does not know is no rules too', async () => {
		vi.stubGlobal(
			'fetch',
			vi.fn(async () => reply(404, { error: 'Device not found' }))
		);
		expect((await getDeviceRules('PC9')).rules).toBeNull();
	});
});

describe('the default rules (#482)', () => {
	test('are read from org-policy, null while none are saved', async () => {
		const fetch = vi.fn(async () => reply(200, { policy: null, updated_at: '' }));
		vi.stubGlobal('fetch', fetch);
		expect((await getDefaultRules()).rules).toBeNull();
		expect(String((fetch.mock.calls[0] as unknown[])[0])).toContain('/api/panel/resource-control/org-policy');
	});

	test('are saved with one PUT of the whole default, and the stored rules come back', async () => {
		const fetch = vi.fn(async () =>
			reply(200, {
				success: true,
				policy: { optical: { policy: 'blocked', audit_log: true } },
				updated_at: 'x'
			})
		);
		vi.stubGlobal('fetch', fetch);
		const read = await saveDefaultRules({ optical: { policy: 'blocked', audit_log: true } });
		expect(rcValuesFrom(read.rules).optical.policy).toBe('blocked');
		const [url, init] = fetch.mock.calls[0] as unknown as [string, RequestInit];
		expect(url).toContain('/api/panel/resource-control/org-policy');
		expect(init.method).toBe('PUT');
		expect(JSON.parse(String(init.body))).toEqual({ optical: { policy: 'blocked', audit_log: true } });
	});

	test('a save keeps the kinds the default has and adds the changed ones only', () => {
		const stored = { usb: { storage_policy: 'blocked', whitelist: [], audit_log: true } };
		const v = rcValuesFrom(stored);
		v.disks.readonly = true;
		const body = defaultRulesBody(v, stored, ['disks']);
		expect(Object.keys(body).sort()).toEqual(['disks', 'usb']);
		expect(body.usb).toEqual({ storage_policy: 'blocked', whitelist: [], audit_log: true });
		expect(body.disks).toMatchObject({ readonly: true });
	});

	test('a first save of the default sends only what was changed', () => {
		const v = rcValuesFrom(null);
		v.optical.policy = 'blocked';
		expect(defaultRulesBody(v, null, ['optical'])).toEqual({
			optical: { policy: 'blocked', audit_log: true }
		});
	});
});

describe('a kind handed back to the default (#519)', () => {
	test('is one DELETE of that kind, and the rules the device follows then come back', async () => {
		const fetch = vi.fn(async () =>
			reply(200, {
				device_id: 'PC 1',
				policy: { usb: { storage_policy: 'blocked', whitelist: [], audit_log: true } },
				sources: { usb: 'default' },
				updated_at: ''
			})
		);
		vi.stubGlobal('fetch', fetch);
		const read = await useDefaultRule('PC 1', 'usb');
		const [url, init] = fetch.mock.calls[0] as unknown as [string, RequestInit];
		expect(url).toContain('/api/panel/resource-control/policies/PC%201/usb');
		expect(init.method).toBe('DELETE');
		expect(read.sources).toEqual({ usb: 'default' });
		expect(rcValuesFrom(read.rules).usb.storage_policy).toBe('blocked');
	});
});
