/**
 * Answers of GET /api/devices/{id}/response for the device panel's
 * Response section, in the shape the contract suite recorded
 * (console/contract/testdata/golden/cases/devices/response.json), with the
 * states a device that takes every action can be in. The component test,
 * the e2e spec and the pictures of the section use them.
 */

const device = '900100001';
const at = '2026-12-07T09:58:00.000Z';
const allowVersion = 'a'.repeat(64);

/** The recorded answer of a device that takes every action, nothing in force */
export function responseView(over: Record<string, unknown> = {}, state: Record<string, unknown> = {}) {
	return {
		device_id: device,
		capabilities: {
			block_sessions: 'device',
			end_sessions: 'typed',
			isolate: true,
			lock_screen: true,
			message: true,
			nudge: true
		},
		state: {
			blocked: false,
			blocked_by: '',
			blocked_since: null,
			isolated: false,
			isolated_by: '',
			isolated_since: null,
			isolated_until: null,
			isolation: 'none',
			report: null,
			report_at: null,
			revision: 0,
			...state
		},
		allow: [
			{ role: 'api', host: 'desk.example.com', ports: [{ port: 443, proto: 'tcp' }] },
			{
				role: 'signal',
				host: 'id.example.com',
				ports: [
					{ port: 21116, proto: 'tcp' },
					{ port: 21116, proto: 'udp' }
				]
			},
			{ role: 'relay', host: 'relay.example.com', ports: [{ port: 21117, proto: 'tcp' }] },
			{ role: 'wazuh_manager', host: 'wazuh.example.com', ports: [{ port: 1514, proto: 'tcp' }] }
		],
		allow_version: allowVersion,
		protected: [],
		actions: [],
		rollback_minutes: 10,
		...over
	};
}

/** One action of the view, as the API answers it */
export function responseAction(kind: string, status: string, over: Record<string, unknown> = {}) {
	return {
		action_id: kind.padEnd(32, '0').slice(0, 32),
		action: kind,
		status,
		code: '',
		message: '',
		result: {},
		revision: 0,
		requested_by: 'e2e_super_admin',
		requested_at: at,
		expires_at: null,
		shown_at: null,
		finished_at: null,
		override: false,
		...over
	};
}

const report = (over: Record<string, unknown>) => ({
	v: 1,
	revision: 2,
	outcome: 'done',
	code: '',
	message: '',
	blocked: false,
	isolated: false,
	allow_version: '',
	confirmed: false,
	released_by: '',
	...over
});

/** The views by name: each a state the section shows in its own words */
export const RESPONSE_VIEWS = {
	pending: responseView(
		{ actions: [responseAction('isolate', 'pending', { revision: 1 })] },
		{ isolated: true, isolated_by: 'e2e_super_admin', isolated_since: at, isolation: 'pending', revision: 1 }
	),
	isolated: responseView(
		{},
		{
			isolated: true,
			isolated_by: 'e2e_super_admin',
			isolated_since: at,
			isolated_until: '2026-12-07T17:58:00.000Z',
			isolation: 'isolated',
			revision: 2,
			report: report({ isolated: true, confirmed: true, allow_version: allowVersion }),
			report_at: at,
			blocked: true,
			blocked_by: 'e2e_super_admin',
			blocked_since: at,
			block_on_device: 'yes'
		}
	),
	outOfDate: responseView(
		{},
		{
			isolated: true,
			isolated_by: 'e2e_super_admin',
			isolated_since: at,
			isolation: 'isolated',
			revision: 2,
			report: report({ isolated: true, confirmed: true, allow_version: 'b'.repeat(64) }),
			report_at: at
		}
	),
	rolledBack: responseView(
		{},
		{ isolated: true, isolated_by: '', isolated_since: at, isolation: 'may_have_rolled_back', revision: 1 }
	),
	released: responseView({}, { revision: 3, report: report({ released_by: 'local_admin' }), report_at: at }),
	otherOrg: responseView(
		{},
		{ isolated: true, isolated_by: '', isolated_since: at, isolation: 'isolated', revision: 2 }
	),
	blockedUnreported: responseView(
		{},
		{
			blocked: true,
			blocked_by: 'unknown (found on the device)',
			blocked_since: at,
			block_on_device: 'unknown',
			revision: 1
		}
	),
	withActions: responseView({
		actions: [
			responseAction('lock_screen', 'pending'),
			responseAction('message', 'refused', { code: 'no_user_session', finished_at: at }),
			responseAction('end_sessions', 'failed', {
				code: 'failed',
				message: 'The session service did not answer',
				finished_at: at
			})
		]
	}),
	// Two locks: one the device can't confirm, one that failed
	lockNotKnown: responseView({
		actions: [
			responseAction('lock_screen', 'failed', {
				action_id: '1'.repeat(32),
				code: 'lock_unconfirmed',
				message: "The screen was asked to lock, but this desktop doesn't say whether it did.",
				finished_at: at
			}),
			responseAction('lock_screen', 'failed', {
				action_id: '2'.repeat(32),
				code: 'failed',
				message: 'The session service did not answer',
				finished_at: at
			})
		]
	}),
	protectedHost: responseView({ protected: ['wazuh_manager'] }),
	noAddress: responseView({ allow: [], allow_version: '' })
};
