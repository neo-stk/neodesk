// @vitest-environment node
import fs from 'node:fs';
import path from 'node:path';
import { describe, expect, it } from 'vitest';
import { rolloutStates, type AgentJobState, type Rollout, type RolloutPlan } from '#lib/api/wazuh.ts';
import {
	agentActions,
	agentReason,
	asksFirst,
	codeKey,
	planNumbers,
	rolloutBody,
	rolloutForm,
	waitReason
} from '#lib/integrations/wazuh/rollout.ts';

const server = path.resolve(__dirname, '../../../../neodesk-server');
const goSource = (file: string) => fs.readFileSync(path.join(server, file), 'utf8');
const en = JSON.parse(fs.readFileSync(path.join(server, 'console/static/files/lang/en.json'), 'utf8'));
const words = en.wazuh_rollout as Record<string, string>;

function job(over: Partial<AgentJobState> = {}): AgentJobState {
	return {
		connection_id: 'wzc_a',
		connection_name: 'Wazuh',
		state: 'missing',
		code: '',
		message: '',
		agent_id: '',
		version: '',
		requested_by: '',
		requested_at: 0,
		updated_at: 0,
		rollout: null,
		upgrade: null,
		agents_sync: true,
		former_server: false,
		...over
	};
}

describe('the actions on a device agent', () => {
	it('offer each action only in the states it applies to', () => {
		expect(agentActions(job({ state: 'missing' }))).toEqual(['install']);
		expect(agentActions(job({ state: 'failed' }))).toEqual(['install']);
		expect(agentActions(job({ state: 'removed' }))).toEqual(['install']);
		expect(agentActions(job({ state: 'missing', former_server: true }))).toEqual(['install', 'remove']);
		expect(agentActions(job({ state: 'outdated' }))).toEqual(['upgrade', 'remove']);
		expect(agentActions(job({ state: 'connected' }))).toEqual(['remove']);
		expect(agentActions(job({ state: 'unmanaged' }))).toEqual(['manage']);
		// Nothing while a job waits or runs
		for (const state of ['installing', 'removing']) expect(agentActions(job({ state }))).toEqual([]);
		// Nothing the rollout knows would be refused
		const out = (reason: string) => ({
			state: 'not_in_scope',
			reason,
			wait: '',
			attempts: 0,
			next_try_at: 0,
			updated_at: 0
		});
		for (const reason of ['client_cant_install', 'no_package', 'fleet_restricted'])
			expect(agentActions(job({ state: 'missing', rollout: out(reason) })), reason).toEqual([]);
		expect(agentActions(job({ state: 'removed', rollout: out('removed') }))).toEqual(['install']);
		// A removal the device didn't confirm: remove again or install again
		expect(agentActions(job({ state: 'failed', rollout: out('removal_failed') }))).toEqual([
			'remove',
			'install'
		]);
	});

	it('say why: not in the rollout by its reason, a failure by its code', () => {
		expect(
			agentReason(
				job({
					rollout: {
						state: 'not_in_scope',
						reason: 'client_cant_install',
						wait: '',
						attempts: 0,
						next_try_at: 0,
						updated_at: 0
					}
				})
			)
		).toEqual({
			key: 'wazuh_rollout.reason_client_cant_install'
		});
		// A failure in words, never its code
		expect(agentReason(job({ state: 'failed', code: 'hash_mismatch' }))).toEqual({
			key: 'wazuh_rollout.code_hash_mismatch'
		});
		expect(words.code_hash_mismatch).toBeTruthy();
		expect(codeKey('Bad Code!')).toBe('wazuh_rollout.code_other');
		// An open job that waits says why
		expect(agentReason(job({ state: 'installing', code: 'wazuh_unreadable' }))).toEqual({
			key: 'wazuh_rollout.code_wazuh_unreadable'
		});
		expect(words.code_wazuh_unreadable).toBeTruthy();
		// A job the rollout queued for a running agent whose client policy
		// differs says so
		expect(
			agentReason(
				job({
					state: 'installing',
					rollout: {
						state: 'installing',
						reason: 'policy',
						wait: '',
						attempts: 0,
						next_try_at: 0,
						updated_at: 0
					}
				})
			)
		).toEqual({ key: 'wazuh_rollout.code_policy' });
		expect(words.code_policy).toBeTruthy();
		expect(words.job_manage).toBeTruthy();
		expect(agentReason(job({ state: 'installing' }))).toBeNull();
		expect(agentReason(job({ state: 'connected' }))).toBeNull();
	});

	it('say why a device waits, with the time of a backoff', () => {
		const waiting = (wait: string) =>
			job({ rollout: { state: 'missing', reason: '', wait, attempts: 1, next_try_at: 42, updated_at: 0 } });
		expect(waitReason(waiting('backoff'))).toEqual({ key: 'wazuh_rollout.wait_backoff', at: 42 });
		expect(waitReason(waiting('offline'))?.key).toBe('wazuh_rollout.wait_offline');
		expect(waitReason(waiting(''))).toBeNull();
		for (const w of ['offline', 'backoff', 'slots']) expect(words[`wait_${w}`], w).toBeTruthy();
		expect(words.wait_backoff).toContain('{time}');
	});
});

describe('the rollout form', () => {
	const saved: Rollout = {
		connection_id: 'wzc_a',
		state: 'running',
		scope: 'group',
		scope_org_id: '',
		scope_group_id: 7,
		version: '',
		org_groups: true,
		groups: ['servers', 'linux'],
		remove_on_delete: false,
		manager_address: '',
		manager_port: 0,
		run_as: 'admin',
		started_at: 0,
		last_run_at: 0,
		last_error: '',
		stop: null,
		counts: {},
		updated_by: 'admin',
		updated_at: 0
	};

	it('sends back what was saved unchanged', () => {
		expect(rolloutBody(rolloutForm(saved), { scope: 'server', org_id: '' })).toEqual({
			scope: 'group',
			scope_org_id: '',
			scope_group_id: 7,
			version: '',
			org_groups: true,
			groups: ['servers', 'linux'],
			remove_on_delete: false,
			manager_address: '',
			manager_port: 0
		});
	});

	it('trims, splits the groups and sends the other scope choice empty', () => {
		const form = {
			...rolloutForm(saved),
			scope: 'organization' as const,
			org: 'acme',
			groups: ' a , ,b ',
			version: ' 4.10.5 ',
			port: '1515'
		};
		const body = rolloutBody(form, { scope: 'server', org_id: '' });
		expect(body).toMatchObject({
			scope_org_id: 'acme',
			scope_group_id: 0,
			groups: ['a', 'b'],
			version: '4.10.5',
			manager_port: 1515
		});
	});

	it('asks first before doing more to devices, and only then', () => {
		const off = { ...saved, state: 'off' as const };
		const body = rolloutBody(rolloutForm(saved), { scope: 'server', org_id: '' });
		expect(asksFirst(off, { ...body, enabled: true })).toBe('on');
		// While it is on: another selection or version asks, the same doesn't
		expect(asksFirst(saved, body)).toBeNull();
		expect(asksFirst(saved, { ...body, scope: 'all', scope_group_id: 0 })).toBe('change');
		expect(asksFirst(saved, { ...body, version: '4.10.5' })).toBe('change');
		expect(asksFirst(off, { ...body, scope: 'all', scope_group_id: 0 })).toBeNull();
		// Switching on the removal with the device asks, keeping it on doesn't
		expect(asksFirst(saved, { ...body, remove_on_delete: true })).toBe('remove_on_delete');
		expect(asksFirst({ ...saved, remove_on_delete: true }, { ...body, remove_on_delete: true })).toBeNull();
		for (const key of ['confirm_on', 'confirm_change'])
			for (const p of ['{scope}', '{install}', '{upgrade}']) expect(words[key], key).toContain(p);
		expect(words.confirm_remove_on_delete).toContain('{count}');
	});

	it('counts what a dry run would do, beyond its lists', () => {
		const plan = {
			action_counts: { ensure: 1200, upgrade: 30, upgrade_job: 2 },
			reason_counts: { no_package: 4, account_scope: 9 },
			counts: { missing: 1200, outdated: 32, connected: 500, not_in_scope: 13 }
		} as unknown as RolloutPlan;
		expect(planNumbers(plan)).toEqual({
			install: 1200,
			upgrade: 32,
			inScope: 1732,
			outOfScope: 13,
			reasons: [
				{ reason: 'account_scope', count: 9 },
				{ reason: 'no_package', count: 4 }
			]
		});
	});

	it("keeps an organization's connection to its own organization", () => {
		const form = { ...rolloutForm(saved), scope: 'organization' as const, org: 'other' };
		expect(rolloutBody(form, { scope: 'organization', org_id: 'acme' }).scope_org_id).toBe('acme');
	});
});

describe('the words follow the server', () => {
	it('every state of a rollout and of a device agent has its label', () => {
		for (const state of [...rolloutStates, 'removed']) expect(words[`state_${state}`], state).toBeTruthy();
		// The server's list is the console's
		const goStates =
			goSource('console/wazuh/rollout.go').match(/var RolloutStates = \[\]string\{([^}]*)\}/)?.[1] ?? '';
		expect(goStates.split(',').length).toBe(rolloutStates.length);
	});

	it('every reason a device is not in scope has its sentence', () => {
		const reasons = ['console/wazuh/rollout.go', 'console/wazuh/agent_actions.go'].flatMap((file) =>
			[...goSource(file).matchAll(/\tReason\w+ += "(\w+)"/g)].map((m) => m[1])
		);
		expect(reasons).toContain('account_scope');
		expect(reasons).toContain('removal_failed');
		for (const reason of reasons) expect(words[`reason_${reason}`], reason).toBeTruthy();
	});

	it('every reason a run queued nothing has its sentence', () => {
		const run = goSource('console/wazuh/rollout_run.go');
		const codes = [...run.matchAll(/return fail\("(\w+)"\)/g)].map((m) => m[1]);
		// The account's refusals answer a dry run too
		const refusals = run.match(/var accountRefusals = map\[string\]string\{([^}]*)\}/)?.[1] ?? '';
		const accounts = [...refusals.matchAll(/"(account_\w+)":/g)].map((m) => m[1]);
		expect(codes.length).toBeGreaterThan(3);
		expect(accounts.length).toBe(4);
		for (const code of [...codes, ...accounts]) expect(words[`error_${code}`], code).toBeTruthy();
	});

	it('every upgrade state and job of a plan has its words', () => {
		for (const state of ['queued', 'running', 'updated', 'failed', 'timeout'])
			expect(words[`upgrade_${state}`], state).toContain('{version}');
		for (const action of ['ensure', 'upgrade', 'upgrade_job'])
			expect(words[`job_${action}`], action).toBeTruthy();
	});
});
