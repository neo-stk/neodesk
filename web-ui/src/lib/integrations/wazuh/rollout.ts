import type {
	AgentAction,
	AgentJobState,
	ConnectionDetail,
	Rollout,
	RolloutInput,
	RolloutPlan
} from '#lib/api/wazuh.ts';
import { splitCommas } from '#lib/util/lists.ts';

/**
 * The actions that apply to a device's agent in its state on a
 * connection: install where there is none (or the last install failed,
 * or a person removed it), upgrade an outdated agent NeoDesk manages,
 * remove one NeoDesk manages, manage one someone else installed. One a
 * former server manages is taken over by an install, or removed. Nothing
 * while a job waits or runs, nor on a device the rollout found can't
 * take the job.
 */
export function agentActions(
	s: Pick<AgentJobState, 'state' | 'rollout'> & { former_server?: boolean }
): AgentAction[] {
	// A device the rollout found unable to take the job gets no action
	// that would only be refused
	const reason = s.rollout?.state === 'not_in_scope' ? s.rollout.reason : '';
	if (reason === 'no_package' || reason === 'client_cant_install' || reason === 'fleet_restricted') return [];
	// A removal the device didn't confirm: remove again, or install again
	if (reason === 'removal_failed') return ['remove', 'install'];
	switch (s.state) {
		case 'missing':
		case 'failed':
		case 'removed':
			return s.former_server ? ['install', 'remove'] : ['install'];
		case 'outdated':
			return ['upgrade', 'remove'];
		case 'connected':
		case 'disconnected':
		case 'installed':
			return ['remove'];
		case 'unmanaged':
			return ['manage'];
	}
	return [];
}

/** Why the agent is as it is, as a string key; null when there is nothing to say */
export function agentReason(s: AgentJobState): { key: string } | null {
	if (s.rollout?.state === 'not_in_scope' && s.rollout.reason)
		return { key: `wazuh_rollout.reason_${s.rollout.reason}` };
	if (s.state === 'failed' && s.code) return { key: codeKey(s.code) };
	// A job the rollout queued for an agent that runs: its NeoDesk client
	// policy is not the one it should have
	if (s.state === 'installing' && s.rollout?.reason === 'policy') return { key: 'wazuh_rollout.code_policy' };
	// An open job that waits, e.g. for Wazuh to check a manage answer
	if (s.state === 'installing' && s.code) return { key: codeKey(s.code) };
	return null;
}

/** The string key of a job's code: its words, never the code itself */
export function codeKey(code: string): string {
	return /^[a-z0-9_]+$/.test(code) ? `wazuh_rollout.code_${code}` : 'wazuh_rollout.code_other';
}

/** Why a device waits for its job, as a string key; null when it doesn't wait */
export function waitReason(s: Pick<AgentJobState, 'rollout'>): { key: string; at: number } | null {
	const w = s.rollout?.wait;
	if (w !== 'offline' && w !== 'backoff' && w !== 'slots') return null;
	return { key: `wazuh_rollout.wait_${w}`, at: s.rollout?.next_try_at ?? 0 };
}

/** The rollout's form as the person changes it */
export interface RolloutForm {
	scope: Rollout['scope'];
	org: string;
	group: number;
	version: string;
	orgGroups: boolean;
	groups: string;
	removeOnDelete: boolean;
	address: string;
	port: string;
}

export function rolloutForm(r: Rollout): RolloutForm {
	return {
		scope: r.scope,
		org: r.scope_org_id,
		group: r.scope_group_id,
		version: r.version,
		orgGroups: r.org_groups,
		groups: r.groups.join(', '),
		removeOnDelete: r.remove_on_delete,
		address: r.manager_address,
		port: r.manager_port ? String(r.manager_port) : ''
	};
}

/**
 * The change the form asks for. An organization's connection rolls out
 * to its own organization only, whatever the form held; a scope's other
 * choice is sent empty.
 */
export function rolloutBody(
	form: RolloutForm,
	connection: Pick<ConnectionDetail, 'scope' | 'org_id'>
): RolloutInput {
	const orgConnection = connection.scope === 'organization';
	return {
		scope: form.scope,
		scope_org_id: form.scope === 'organization' ? (orgConnection ? (connection.org_id ?? '') : form.org) : '',
		scope_group_id: form.scope === 'group' ? Number(form.group) : 0,
		version: form.version.trim(),
		org_groups: form.orgGroups,
		groups: splitCommas(form.groups),
		remove_on_delete: form.removeOnDelete,
		manager_address: form.address.trim(),
		manager_port: form.port.trim() ? Number(form.port) : 0
	};
}

/** The numbers a person confirms: devices that get an agent, agents upgraded, devices out of scope by why */
export interface PlanNumbers {
	install: number;
	upgrade: number;
	inScope: number;
	outOfScope: number;
	reasons: { reason: string; count: number }[];
}

export function planNumbers(plan: RolloutPlan): PlanNumbers {
	const a = plan.action_counts;
	const reasons = Object.entries(plan.reason_counts)
		.filter(([, n]) => n > 0)
		.map(([reason, count]) => ({ reason, count }))
		.sort((x, y) => y.count - x.count || x.reason.localeCompare(y.reason));
	const outOfScope = reasons.reduce((sum, r) => sum + r.count, 0);
	const all = Object.values(plan.counts).reduce((sum, n) => sum + n, 0);
	return {
		install: a.ensure ?? 0,
		upgrade: (a.upgrade ?? 0) + (a.upgrade_job ?? 0),
		inScope: all - outOfScope,
		outOfScope,
		reasons
	};
}

/**
 * What saving the form asks first, given the rollout as saved: switching
 * it on, changing which devices or which version while it is on, and
 * switching on the removal of agents with their devices each ask with the
 * numbers of a dry run. null: the save asks nothing.
 */
export function asksFirst(saved: Rollout, body: RolloutInput): 'on' | 'change' | 'remove_on_delete' | null {
	if (body.enabled === true && saved.state === 'off') return 'on';
	if (saved.state !== 'off') {
		const selection = (r: RolloutInput) => `${r.scope}|${r.scope_org_id}|${r.scope_group_id}|${r.version}`;
		const was = selection({
			scope: saved.scope,
			scope_org_id: saved.scope_org_id,
			scope_group_id: saved.scope_group_id,
			version: saved.version
		});
		if (body.scope !== undefined && selection(body) !== was) return 'change';
	}
	if (body.remove_on_delete === true && !saved.remove_on_delete) return 'remove_on_delete';
	return null;
}
