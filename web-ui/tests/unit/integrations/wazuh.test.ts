// @vitest-environment node
import { readFileSync, readdirSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it, vi } from 'vitest';
import type { Connection, EventStatus, EventTarget, Loopback, TestResult } from '#lib/api/wazuh.ts';
import { wazuhDocsHref } from '#lib/integrations/wazuh/docs.ts';
import {
	offersEventMode,
	oneGroup,
	packCommands,
	serverOnly,
	wazuhReach
} from '#lib/integrations/wazuh/reach.svelte.ts';
import { goConstants } from './go-constants.ts';
import {
	adminErrors,
	connectionBody,
	connectionErrors,
	connectionForm,
	emptyLogins,
	eventBody,
	eventBudgetLimit,
	eventErrors,
	eventForm,
	fileConfig,
	loginBody
} from '#lib/integrations/wazuh/forms.ts';
import {
	createdSetupObjects,
	eventState,
	eventsNotice,
	indexPurpose,
	loopbackDetail,
	loopbackTone,
	pollLoopback,
	roleNoteKey,
	setupStepLabel,
	stageLabel,
	testDetails
} from '#lib/integrations/wazuh/results.ts';

const langDir = resolve(__dirname, '../../../../neodesk-server/console/static/files/lang');
const languages = readdirSync(langDir)
	.filter((name) => name.endsWith('.json'))
	.map((file) => ({ file, strings: JSON.parse(readFileSync(resolve(langDir, file), 'utf8')) }));

/** Each key has a text in every language the console ships */
function expectInEveryLanguage(keys: readonly string[]) {
	expect(languages).toHaveLength(26);
	for (const { file, strings } of languages)
		for (const key of new Set(keys)) {
			const text = key.split('.').reduce((value, part) => value?.[part], strings);
			expect(text, `${file}: ${key}`).toBeTypeOf('string');
			expect(text.trim(), `${file}: ${key}`).not.toBe('');
		}
}

const saved: Connection = {
	id: 'wzc_a',
	name: 'Office',
	scope: 'organization',
	org_id: 'a',
	enabled: true,
	sync: { agents: true, alerts: false, vulnerabilities: false, sca: false, inventory: false },
	agent_group: '',
	whole_manager: false,
	audit_file: false,
	sca_policy: false,
	client_min_version: '',
	sca_policy_warnings: [],
	api_url: 'https://wazuh.example.com:55000',
	api_user: 'reader',
	api_password: true,
	indexer_url: 'https://wazuh.example.com:9200',
	indexer_user: 'indexer',
	indexer_password: true,
	ca_certs: '',
	dashboard_url: '',
	request_budget_count: 30,
	version: '',
	cluster_name: '',
	last_test_at: 0,
	last_test_ok: false,
	setup_objects: {},
	setup_running: false,
	orphaned: false
};

const target: EventTarget = {
	enabled: false,
	mode: 'file',
	events: [],
	include_file_names: false,
	custom_fields: false,
	request_budget_count: 20,
	effective_request_budget_count: 20,
	syslog_address: '',
	file_path: '/data/wazuh/neodesk.json',
	eligible_event_types: ['device.offline'],
	state: 'disabled',
	reason: '',
	last_loopback: null
};

const check = (state: Loopback['state'], stage: Loopback['stage']): Loopback => ({
	state,
	stage,
	message: state,
	delay_seconds: 0,
	recent_neodesk_alerts: null
});

describe('Wazuh connection form', () => {
	it('requires the selected organization and reader logins only for configured addresses', () => {
		const form = {
			...connectionForm(),
			scope: 'organization' as const,
			name: ' Office ',
			api_url: saved.api_url
		};
		expect(connectionErrors(form, null, 'manual')).toEqual({
			org_id: 'wazuh.organization_required',
			api_user: 'wazuh.user_required',
			api_password: 'wazuh.password_required'
		});
		Object.assign(form, { org_id: 'a', api_user: 'reader', api_password: 'pw' });
		expect(connectionErrors(form, null, 'manual')).toEqual({});
		expect(connectionBody(form, null, 'manual')).toMatchObject({
			scope: 'organization',
			org_id: 'a',
			name: 'Office',
			api_user: 'reader',
			api_password: 'pw'
		});
		expect(connectionBody(form, null, 'manual')).not.toHaveProperty('indexer_password');
		expect(connectionBody(form, null, 'setup')).not.toHaveProperty('api_password');
	});

	it('preserves stored credentials and scope, and resends the user when changing an address', () => {
		const form = connectionForm(saved);
		expect(connectionBody({ ...form, name: 'Site', org_id: 'b' }, saved, 'manual')).toEqual({ name: 'Site' });
		expect(connectionBody({ ...form, api_url: saved.api_url + '/' }, saved, 'manual')).toEqual({});
		form.api_url = 'https://second.example.com:55000';
		expect(connectionErrors(form, saved, 'manual')).toEqual({ api_password: 'wazuh.password_required' });
		expect(connectionErrors(form, saved, 'setup')).toEqual({ api_url: 'wazuh.change_address_manual' });
		form.api_password = 'new-password';
		expect(connectionBody(form, saved, 'manual')).toEqual({
			api_url: form.api_url,
			api_user: saved.api_user,
			api_password: form.api_password
		});
		expect(
			connectionErrors(form, { ...saved, setup_objects: { api: { role: { name: 'owned' } } } }, 'setup')
		).toEqual({});
	});

	it('starts an organization admin on its first organization and sends the whole manager only when it changes', () => {
		// An account that isn't server-wide makes no connection of the server
		const own = connectionForm(null, false, 'acme');
		expect(own.scope).toBe('organization');
		expect(own.org_id).toBe('acme');
		expect(connectionForm(null).scope).toBe('server');
		const org = { ...saved, scope: 'organization' as const, org_id: 'acme', agent_group: 'neodesk-acme' };
		const form = connectionForm(org);
		expect(form.whole_manager).toBe(false);
		expect(connectionBody(form, org, 'manual')).not.toHaveProperty('whole_manager');
		expect(connectionBody({ ...form, whole_manager: true }, org, 'manual')).toMatchObject({
			whole_manager: true
		});
		expect(
			connectionBody({ ...connectionForm(null), whole_manager: true }, null, 'manual')
		).not.toHaveProperty('whole_manager');
	});

	it('knows a one-group connection', () => {
		expect(oneGroup({ scope: 'organization' })).toBe(true);
		expect(oneGroup({ scope: 'organization', whole_manager: true })).toBe(false);
		expect(oneGroup({ scope: 'server' })).toBe(false);
	});

	it('keeps the pack and the API event mode of a shared Wazuh to an account of the whole server', () => {
		const shared = { scope: 'organization' };
		const org = { serverWide: false };
		const server = { serverWide: true };
		expect(serverOnly(shared, org)).toBe(true);
		expect(serverOnly(shared, server)).toBe(false);
		expect(serverOnly({ scope: 'organization', whole_manager: true }, org)).toBe(false);
		expect(serverOnly({ scope: 'server' }, org)).toBe(false);
		// the list's answer is the default
		wazuhReach.serverWide = true;
		expect(serverOnly(shared)).toBe(false);
		wazuhReach.serverWide = false;
		expect(serverOnly(shared)).toBe(true);

		// an organization's admin gets the file mode; the API mode stays shown while the connection is in it
		expect(offersEventMode('api', 'file', true)).toBe(false);
		expect(offersEventMode('api', 'api', true)).toBe(true);
		expect(offersEventMode('file', 'file', true)).toBe(true);
		expect(offersEventMode('api', 'file', false)).toBe(true);

		// the pack's state shows, its actions don't
		for (const action of ['install', 'update', 'install_again', 'remove']) {
			expect(packCommands(action, true)).toBe('server_only');
			expect(packCommands(action, false)).toBe('buttons');
		}
		expect(packCommands(null, true)).toBe('none');
	});

	it('keeps administrator credentials in the separate request and checks each supplied pair', () => {
		const logins = {
			...emptyLogins,
			api_user: ' admin ',
			api_password: ' once ',
			indexer_user: 'indexadmin'
		};
		expect(adminErrors(logins, true, 'create')).toEqual({ indexer_password: 'wazuh.password_required' });
		expect(adminErrors(emptyLogins, true, 'delete')).toEqual({});
		expect(loginBody(logins, false)).toEqual({ api_user: 'admin', api_password: ' once ' });
	});
});

describe('Wazuh event settings', () => {
	it('uses an empty subscription for all, and omits settings for a different mode', () => {
		const savedTarget = { ...target, events: ['device.offline'] };
		const form = {
			...eventForm(savedTarget),
			all: true,
			request_budget_count: '11',
			syslog_address: 'tcp://wazuh.example.com:514'
		};
		expect(eventBody(form, savedTarget)).toEqual({ events: [] });
		expect(eventBody({ ...form, mode: 'api' }, savedTarget)).toEqual({
			mode: 'api',
			events: [],
			request_budget_count: 11
		});
		expect(eventBody({ ...form, mode: 'syslog' }, savedTarget)).toEqual({
			mode: 'syslog',
			events: [],
			syslog_address: 'tcp://wazuh.example.com:514'
		});
	});

	it('reserves five requests, rejects encrypted syslog and prevents an empty selection', () => {
		const form = eventForm(target);
		expect(eventBudgetLimit(4)).toBe(0);
		expect(eventBudgetLimit(60)).toBe(30);
		expect(eventErrors({ ...form, mode: 'api', request_budget_count: '6' }, target, 10)).toEqual({
			request_budget_count: 'wazuh.event_budget_error'
		});
		expect(eventErrors({ ...form, mode: 'api' }, target, 10)).toEqual({});
		expect(
			eventErrors(
				{ ...form, mode: 'syslog', syslog_address: 'tls://wazuh.example.com', all: false },
				target,
				30
			)
		).toEqual({ syslog_address: 'wazuh.syslog_address_error', events: 'wazuh.select_events' });
		expect(fileConfig('/data/a&b/neodesk.json')).toContain('<location>/data/a&amp;b/neodesk.json</location>');
		// Without it a restarted agent skips what was written while it was down
		expect(fileConfig('/data/neodesk.json')).toContain('<only-future-events>no</only-future-events>');
	});
});

describe('Go constants read by these tests', () => {
	it('reads a constant with a type or a comment after it', () => {
		const go = [
			'const (',
			'\tStageAPILogin = "api.login"',
			'\tStageAPIX     = "api.x" // a stage with a comment',
			'\tStageTyped Stage = "api.typed"',
			'\tOther = "no"',
			')'
		].join('\n');
		expect(goConstants(go, 'Stage')).toEqual(['api.login', 'api.x', 'api.typed']);
	});
});

describe('Wazuh roles for the manual setup', () => {
	it('names what NeoDesk reads from every index pattern of the server in every language', () => {
		// v4IndexPatterns in v4.go: a new pattern without its purpose shows only its name
		const go = readFileSync(resolve(__dirname, '../../../../neodesk-server/console/wazuh/v4.go'), 'utf8');
		const patterns = [...go.matchAll(/\{Pattern: "([^"]+)", Purpose:/g)].map(([, p]) => p);
		expect(patterns).toContain('wazuh-alerts-*');
		expect(Object.keys(indexPurpose).sort()).toEqual(patterns.sort());
		expectInEveryLanguage(Object.values(indexPurpose));
		expectInEveryLanguage(['wazuh.setup_docs']);
	});

	it('says every note of the API role in the console language, in English as the server says it', () => {
		// v4.go sets each note from a constant; a new one fails here until the console has a key for it
		const go = readFileSync(resolve(__dirname, '../../../../neodesk-server/console/wazuh/v4.go'), 'utf8');
		const set = [...go.matchAll(/Note(?::|\s*=)\s*(\w+Note)\b/g)].map(([, name]) => name);
		expect([...new Set(set)].sort()).toEqual([
			'createAgentNote',
			'createGroupNote',
			'defaultGroupNote',
			'restartNote'
		]);
		const en = languages.find(({ file }) => file === 'en.json')?.strings;
		const cases = [
			{ action: 'manager:restart', resource: '*:*:*', note: 'restartNote' },
			{ action: 'agent:create', resource: '*:*:*', note: 'createAgentNote' },
			{ action: 'group:create', resource: '*:*:*', note: 'createGroupNote' },
			{ action: 'agent:modify_group', resource: 'agent:group:default', note: 'defaultGroupNote' }
		];
		for (const { action, resource, note } of cases) {
			const key = roleNoteKey({ action, resource });
			const english = key.split('.').reduce((value, part) => value?.[part], en);
			const server = go.match(new RegExp(`\\b${note} = "([^"]+)"`))?.[1];
			expect(server, note).toBeTypeOf('string');
			expect(english, `${action} ${resource}`).toBe(server);
		}
		expectInEveryLanguage(cases.map((c) => roleNoteKey(c)));
		// the organization's own group needs no note
		expect(roleNoteKey({ action: 'agent:modify_group', resource: 'agent:group:neodesk-acme' })).toBe('');
		expect(roleNoteKey({ action: 'agent:read', resource: 'agent:group:neodesk-acme' })).toBe('');
	});

	it('links the docs section on what the setup creates in the console language', () => {
		expect(wazuhDocsHref('let-neodesk-create-the-users', 'de')).toBe(
			'https://docs.neode.sk/de/operations/wazuh/#let-neodesk-create-the-users'
		);
		expect(wazuhDocsHref('let-neodesk-create-the-users', 'fr')).toBe(
			'https://docs.neode.sk/operations/wazuh/#let-neodesk-create-the-users'
		);
	});
});

describe('Wazuh events notice', () => {
	const status = (over: Partial<EventStatus>): EventStatus => ({
		enabled: true,
		mode: 'file',
		state: 'unavailable',
		reason: 'WAZUH_FILE_GID must be a nonnegative numeric group ID.',
		last_loopback: null,
		...over
	});

	it('keeps the server reason under the sentence when events are unavailable', () => {
		expect(eventsNotice(status({}), false)).toEqual({
			key: 'wazuh.events_unavailable',
			reason: 'WAZUH_FILE_GID must be a nonnegative numeric group ID.'
		});
		expect(eventsNotice(status({ reason: ' ' }), false)).toEqual({
			key: 'wazuh.events_unavailable',
			reason: ''
		});
	});

	it('says the orphaned connection, the request budget and the API mode in the console words alone', () => {
		expect(eventsNotice(status({}), true)).toEqual({ key: 'wazuh.orphaned', reason: '' });
		expect(eventsNotice(status({ mode: 'api' }), false)).toEqual({
			key: 'wazuh.event_budget_unavailable',
			reason: ''
		});
		expect(eventsNotice(status({ state: 'unsupported' }), false)).toEqual({
			key: 'wazuh.mode_api_hint',
			reason: ''
		});
		expect(eventsNotice(status({ state: 'ready' }), false)).toBeNull();
	});
});

describe('Wazuh test results', () => {
	it('labels every connection stage defined by the server in every shipped language', () => {
		// Every Stage... constant of the server's Wazuh package names a stage
		// a test can return; a new one without a label shows its raw id
		const root = resolve(__dirname, '../../../../neodesk-server/console');
		const pkg = resolve(root, 'wazuh');
		const stages = readdirSync(pkg)
			.filter((name) => name.endsWith('.go') && !name.endsWith('_test.go'))
			.flatMap((name) => goConstants(readFileSync(resolve(pkg, name), 'utf8'), 'Stage'))
			.filter((id) => /^[a-z]+\.[a-z_]+$/.test(id));
		expect(stages).toContain('api.role_scope');
		expect(Object.keys(stageLabel).sort()).toEqual(stages.sort());
		expectInEveryLanguage(Object.values(stageLabel));
	});

	it('names what each setup step worked on in the console words and keeps the object name', () => {
		expect(setupStepLabel('policies of role neodesk-1a2b3c4d5e6f7a8b')).toEqual({
			label: 'wazuh.setup_role_policies',
			name: 'neodesk-1a2b3c4d5e6f7a8b'
		});
		expect(setupStepLabel('admin sign-in')).toEqual({ label: 'wazuh.setup_admin_login', name: '' });
		expect(setupStepLabel('something new neodesk-x')).toEqual({ label: '', name: 'neodesk-x' });
		// every kind the server's setup and delete name (v4.go)
		const kinds = [
			'admin sign-in',
			'version',
			'policies',
			'roles',
			'users',
			'policy',
			'role',
			'user',
			'role mapping',
			'policies of role',
			'other policies of role',
			'role of user',
			'other roles of user'
		];
		const labels = kinds.map((kind) => setupStepLabel(kind).label);
		expect(labels.filter((label) => !label)).toEqual([]);
		expectInEveryLanguage(labels);
	});

	it('lists the objects the setup made by name and marks the ones it was only about to make', () => {
		const objects = createdSetupObjects({
			api: {
				policies: [{ name: 'neodesk-a-agents' }],
				role: { name: 'neodesk-a' },
				user: { name: 'neodesk-a', pending: true }
			},
			indexer: { role: { name: 'neodesk-a' }, user: { name: 'neodesk-a' }, mapping: { name: 'neodesk-a' } }
		});
		expect(
			objects.map(
				({ target, label, name, pending }) => `${target} ${label} ${name}${pending ? ' pending' : ''}`
			)
		).toEqual([
			'api wazuh.setup_policy neodesk-a-agents',
			'api wazuh.setup_role neodesk-a',
			'api wazuh.setup_user neodesk-a pending',
			'indexer wazuh.setup_role neodesk-a',
			'indexer wazuh.setup_user neodesk-a',
			'indexer wazuh.setup_role_mapping neodesk-a'
		]);
		expect(JSON.stringify(objects)).not.toMatch(/password/i);
		expectInEveryLanguage([...objects.map(({ label }) => label), 'wazuh.object_pending']);
	});

	it('says the arrival check in the console words, never the server message', () => {
		const target = (state: Loopback['state'], recent: boolean | null = null): EventStatus => ({
			enabled: true,
			mode: 'api',
			state: 'ready',
			reason: '',
			last_loopback: {
				state,
				stage: 'pipeline',
				message: 'English from the server.',
				delay_seconds: 1,
				recent_neodesk_alerts: recent
			}
		});
		expect(loopbackDetail(target('found'))).toEqual(['wazuh.loopback_detail_found']);
		expect(loopbackDetail(target('not_found', true))).toEqual([
			'wazuh.loopback_detail_api',
			'wazuh.loopback_detail_threshold',
			'wazuh.loopback_detail_recent_alerts'
		]);
		expect(loopbackDetail(target('not_found', false)).at(-1)).toBe('wazuh.loopback_detail_no_recent_alerts');
		expect(loopbackDetail(target('not_found'))).toHaveLength(2);
		expect(loopbackDetail(target('pending'))).toEqual([]);
		const keys = (['found', 'not_checked', 'not_sent', 'indexer_unreadable', 'pending'] as const).flatMap(
			(state) => loopbackDetail(target(state))
		);
		for (const mode of ['file', 'api', 'syslog'] as const)
			keys.push(
				...loopbackDetail({ ...target('not_found', true), mode }),
				'wazuh.loopback_detail_no_recent_alerts'
			);
		expectInEveryLanguage(keys);
	});

	it('keeps stage order, warning text, denied resources and hidden counts', () => {
		const result: TestResult = {
			ok: false,
			stored: true,
			tested_at: 0,
			stages: [
				{ id: 'api.reachable', state: 'ok', message: 'Reached.' },
				{ id: 'api.version', state: 'warning', message: 'Untested version.' },
				{ id: 'api.permission', subject: 'agent:read', state: 'failed', message: 'Permission denied.' }
			],
			missing_permissions: [
				{ action: 'agent:read', resource: 'agent:id:*', purpose: 'Read agents', denied: ['agent:id:007'] }
			],
			unreadable_indices: ['wazuh-alerts-*'],
			hidden_values: ['cluster', 'node']
		};
		const report = testDetails(result);
		expect(report.stages.map(({ label, tone }) => [label, tone])).toEqual([
			['wazuh.stage_api_address', 'good'],
			['wazuh.version', 'warning'],
			['wazuh.stage_api_permission', 'danger']
		]);
		expect(report.warnings.map(({ message }) => message)).toEqual(['Untested version.']);
		expect(report.permissions[0]?.denied).toEqual(['agent:id:007']);
		expect(report.unreadableIndices).toEqual(['wazuh-alerts-*']);
		expect(report.hiddenCount).toBe(2);
	});

	it('polls pending until a terminal result and stops if a settings change clears it', async () => {
		const initial = check('pending', 'queued');
		const pending = check('pending', 'delivery');
		const found = check('found', 'complete');
		const stopped = { ...target, last_loopback: null };
		const read = vi
			.fn()
			.mockResolvedValueOnce({ ...target, last_loopback: pending })
			.mockResolvedValueOnce({ ...target, last_loopback: found });
		const update = vi.fn();
		const signal = new AbortController().signal;
		await expect(pollLoopback(initial, read, update, signal, 0)).resolves.toEqual(found);
		expect(read).toHaveBeenCalledTimes(2);
		expect(update.mock.calls.map(([next]) => next.last_loopback.stage)).toEqual(['delivery', 'complete']);
		read.mockResolvedValueOnce(stopped);
		await expect(pollLoopback(initial, read, update, signal, 0)).resolves.toBeNull();
		expect(update).toHaveBeenLastCalledWith(stopped);
	});

	it('stops polling when the test event is not found', async () => {
		const result = check('not_found', 'pipeline');
		const read = vi.fn().mockResolvedValue({ ...target, last_loopback: result });
		const update = vi.fn();
		await expect(
			pollLoopback(check('pending', 'queued'), read, update, new AbortController().signal, 0, 1000)
		).resolves.toEqual(result);
		expect(read).toHaveBeenCalledTimes(1);
		expect(update).toHaveBeenCalledOnce();
	});

	it('limits polling even when a read is still in flight', async () => {
		vi.useFakeTimers();
		try {
			const pending = check('pending', 'delivery');
			const read = vi.fn(
				(signal: AbortSignal) =>
					new Promise<EventTarget>((_, reject) => {
						signal.addEventListener('abort', () => reject(signal.reason), { once: true });
					})
			);
			const update = vi.fn();
			const finished = pollLoopback(pending, read, update, new AbortController().signal, 2, 10);
			await vi.advanceTimersByTimeAsync(10);
			await expect(finished).resolves.toEqual(pending);
			expect(read).toHaveBeenCalledOnce();
			expect(read.mock.calls[0]?.[0].aborted).toBe(true);
			expect(update).not.toHaveBeenCalled();
		} finally {
			vi.useRealTimers();
		}
	});

	it('uses the right tone for each test event state', () => {
		expect(loopbackTone).toEqual({
			pending: 'waiting',
			not_checked: 'neutral',
			not_sent: 'danger',
			indexer_unreadable: 'danger',
			not_found: 'warning',
			found: 'good'
		});
	});

	it('cancels the delay or an in-flight read when closing the connection', async () => {
		const ctrl = new AbortController();
		const read = vi.fn();
		const update = vi.fn();
		const pending = pollLoopback(check('pending', 'queued'), read, update, ctrl.signal);
		ctrl.abort();
		await expect(pending).rejects.toMatchObject({ name: 'AbortError' });
		expect(read).not.toHaveBeenCalled();

		const inFlight = new AbortController();
		read.mockImplementationOnce(async () => {
			inFlight.abort();
			return { ...target, last_loopback: check('found', 'complete') };
		});
		await expect(
			pollLoopback(check('pending', 'queued'), read, update, inFlight.signal, 0)
		).rejects.toMatchObject({ name: 'AbortError' });
		expect(update).not.toHaveBeenCalled();
	});

	it('lets the server report that a mode is unavailable ahead of an old successful check', () => {
		const last_loopback = check('found', 'complete');
		expect(eventState({ ...target, state: 'unsupported', last_loopback })).toBe('wazuh.events_unavailable');
		expect(eventState({ ...target, state: 'disabled', last_loopback })).toBe('auditforward.state_off');
		expect(eventState({ ...target, state: 'ready', last_loopback })).toBe('wazuh.loopback_found');
	});
});
