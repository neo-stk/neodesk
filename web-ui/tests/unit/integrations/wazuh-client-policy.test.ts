// @vitest-environment node
import fs from 'node:fs';
import path from 'node:path';
import { describe, expect, it } from 'vitest';
import { needsAgentsSync, policyWarningKeys } from '#lib/integrations/wazuh/client-policy.ts';

const server = path.resolve(__dirname, '../../../../neodesk-server');
const en = JSON.parse(fs.readFileSync(path.join(server, 'console/static/files/lang/en.json'), 'utf8'));
// The warnings the server names (console/wazuh/sca_policy.go), read from its source
const goWarnings = [
	...fs
		.readFileSync(path.join(server, 'console/wazuh/sca_policy.go'), 'utf8')
		.matchAll(/\tWarn\w+\s*=\s*"([a-z_]+)"/g)
].map((m) => m[1] ?? '');

describe("the NeoDesk client's policy on the connection page", () => {
	it('names every warning the server sends in words, only while the switch is on', () => {
		expect(goWarnings.length).toBeGreaterThanOrEqual(6);
		const keys = policyWarningKeys({ sca_policy: true, sca_policy_warnings: goWarnings });
		for (const key of keys) {
			const [group = '', name = ''] = key.split('.');
			expect(key).not.toBe('wazuh_policy.warn_other');
			expect(en[group]?.[name], key).toBeTypeOf('string');
		}
		expect(policyWarningKeys({ sca_policy: false, sca_policy_warnings: goWarnings })).toEqual([]);
		expect(policyWarningKeys({ sca_policy: true, sca_policy_warnings: ['something_new'] })).toEqual([
			'wazuh_policy.warn_other'
		]);
	});

	it('holds install, manage and upgrade back without the agents sync, never remove', () => {
		for (const action of ['install', 'manage', 'upgrade']) {
			expect(needsAgentsSync({ agents_sync: false }, action)).toBe(true);
			expect(needsAgentsSync({ agents_sync: true }, action)).toBe(false);
		}
		expect(needsAgentsSync({ agents_sync: false }, 'remove')).toBe(false);
	});
});
