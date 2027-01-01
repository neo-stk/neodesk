// @vitest-environment node
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { verifyAudit } from '../../../src/lib/api/forwarding.ts';
import type { Target } from '../../../src/lib/api/integrations.ts';
import { auditTab } from '../../../src/lib/people/audit.ts';
import {
	DEFAULT_EVENTS,
	buildAddress,
	createBody,
	eventLabel,
	facilityLabel,
	fieldOfCode,
	formErrors,
	formFor,
	otherEvents,
	parseAddress,
	parseDays,
	patchBody,
	portForScheme,
	problemText,
	splitPasted,
	stateSince,
	targetState
} from '../../../src/lib/people/forwarding.ts';

function target(over: Partial<Target> = {}): Target {
	return {
		id: 'int_1',
		kind: 'syslog',
		name: 'Graylog',
		url: 'tls://siem.example.com:6514',
		events: ['audit.entry', 'signin.failed'],
		settings: { format: 'json', facility: 13 },
		enabled: true,
		disabled_reason: '',
		failures: 0,
		failing_since: 0,
		last_success_at: 0,
		last_failure_at: 0,
		...over
	} as Target;
}

describe('syslog address', () => {
	test('splits an address into transport, host and port', () => {
		expect(parseAddress('tls://siem.example.com:6514')).toEqual({
			scheme: 'tls',
			host: 'siem.example.com',
			port: 6514
		});
		expect(parseAddress('UDP://10.0.0.5')).toEqual({ scheme: 'udp', host: '10.0.0.5', port: null });
		expect(parseAddress('tcp://[2001:db8::1]:514')).toEqual({
			scheme: 'tcp',
			host: '2001:db8::1',
			port: 514
		});
	});

	test('refuses what the server would refuse', () => {
		expect(parseAddress('https://siem.example.com')).toBeNull();
		expect(parseAddress('tls://user@siem:6514')).toBeNull();
		expect(parseAddress('tls://siem:6514/path')).toBeNull();
		expect(parseAddress('tls://siem:70000')).toBeNull();
		expect(parseAddress('tls://')).toBeNull();
		expect(parseAddress('siem.example.com:6514')).toBeNull();
	});

	test('builds the address with the default port and IPv6 in brackets', () => {
		expect(buildAddress({ scheme: 'tls', host: 'siem', port: null })).toBe('tls://siem:6514');
		expect(buildAddress({ scheme: 'udp', host: ' siem ', port: null })).toBe('udp://siem:514');
		expect(buildAddress({ scheme: 'tcp', host: '2001:db8::1', port: 1514 })).toBe('tcp://[2001:db8::1]:1514');
		expect(buildAddress({ scheme: 'tcp', host: '[2001:db8::1]', port: 1514 })).toBe(
			'tcp://[2001:db8::1]:1514'
		);
	});

	test('a default port follows the transport, a port typed by hand stays', () => {
		expect(portForScheme('6514', 'tls', 'udp')).toBe('514');
		expect(portForScheme('514', 'udp', 'tls')).toBe('6514');
		expect(portForScheme('', 'tcp', 'tls')).toBe('6514');
		expect(portForScheme('1514', 'tls', 'tcp')).toBe('1514');
	});

	test('a whole address pasted into the host field is split', () => {
		expect(splitPasted('tcp://graylog:1514')).toEqual({ scheme: 'tcp', host: 'graylog', port: 1514 });
		expect(splitPasted('graylog')).toBeNull();
	});
});

describe('target form', () => {
	test('a new target is TLS on 6514 with JSON, the audit log and all sign-ins', () => {
		const f = formFor(null);
		expect(f.scheme).toBe('tls');
		expect(f.port).toBe('6514');
		expect(f.format).toBe('json');
		expect(f.facility).toBe(13);
		expect(f.events).toEqual([
			'audit.entry',
			'signin.succeeded',
			'signin.failed',
			'signin.blocked',
			'signin.locked_out',
			'signin.second_factor_required',
			'signin.second_factor_failed'
		]);
	});

	test('the framing and header use the defaults until changed', () => {
		const x = target();
		const f = formFor(x);
		expect(f).toMatchObject({ framing: 'octet', header: 'rfc5424' });
		expect(patchBody(x, f)).toEqual({});
		const next = { ...f, framing: 'newline' as const, header: 'rfc3164' as const };
		expect(createBody(next).settings).toMatchObject({ framing: 'newline', header: 'rfc3164' });
		expect(patchBody(x, next).settings).toMatchObject({ framing: 'newline', header: 'rfc3164' });
		const saved = target({ settings: createBody(next).settings });
		expect(formFor(saved)).toMatchObject({ framing: 'newline', header: 'rfc3164' });
		expect(patchBody(saved, f).settings).toEqual(createBody(f).settings);
		expect(patchBody(target({ settings: { framing: 'octet', header: 'rfc5424' } }), f)).toEqual({});
	});

	test('UDP omits framing from create and update', () => {
		const x = target({ settings: { framing: 'newline' } });
		const f = { ...formFor(x), scheme: 'udp' as const };
		expect(createBody(f).settings).not.toHaveProperty('framing');
		expect(patchBody(x, f).settings).not.toHaveProperty('framing');
	});

	test('create sends kind, address, events and only the settings that are set', () => {
		const f = { ...formFor(null), name: ' SIEM ', host: 'siem.example.com', hostname: 'nd-prod' };
		expect(createBody(f)).toEqual({
			kind: 'syslog',
			name: 'SIEM',
			url: 'tls://siem.example.com:6514',
			events: [...DEFAULT_EVENTS],
			settings: { format: 'json', facility: 13, app_name: 'neodesk', hostname: 'nd-prod' }
		});
	});

	test('certificates go only with a TLS address', () => {
		const pem = '-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----';
		const f = { ...formFor(null), name: 'x', host: 'h', caPem: pem, tlsServerName: 'siem.local' };
		expect(createBody(f).settings).toMatchObject({ ca_pem: pem + '\n', tls_server_name: 'siem.local' });
		const udp = { ...f, scheme: 'udp' as const, port: '514' };
		expect(createBody(udp).settings).not.toHaveProperty('ca_pem');
		expect(createBody(udp).settings).not.toHaveProperty('tls_server_name');
		expect(createBody(udp).url).toBe('udp://h:514');
	});

	test('an edit reads the target back into the form', () => {
		const f = formFor(
			target({
				url: 'udp://10.1.2.3:1514',
				settings: { format: 'cef', facility: 4, app_name: 'nd', hostname: 'desk' }
			})
		);
		expect(f).toMatchObject({
			scheme: 'udp',
			host: '10.1.2.3',
			port: '1514',
			format: 'cef',
			facility: 4,
			appName: 'nd',
			hostname: 'desk'
		});
	});

	test('a change sends only the fields that changed', () => {
		const x = target();
		expect(patchBody(x, formFor(x))).toEqual({});
		expect(patchBody(x, { ...formFor(x), name: 'Splunk' })).toEqual({ name: 'Splunk' });
		expect(patchBody(x, { ...formFor(x), port: '1514' })).toEqual({ url: 'tls://siem.example.com:1514' });
		// The events in another order are the same events
		expect(patchBody(x, { ...formFor(x), events: ['signin.failed', 'audit.entry'] })).toEqual({});
		expect(patchBody(x, { ...formFor(x), events: ['audit.entry'] })).toEqual({ events: ['audit.entry'] });
		// The settings go whole: the server replaces them
		expect(patchBody(x, { ...formFor(x), facility: 4 })).toEqual({
			settings: { format: 'json', facility: 4, app_name: 'neodesk' }
		});
	});

	test('moving a TLS target with certificates to UDP drops them from the settings', () => {
		const x = target({ settings: { format: 'json', facility: 13, ca_pem: 'PEM', tls_server_name: 'n' } });
		const body = patchBody(x, { ...formFor(x), scheme: 'udp', port: '514' });
		expect(body.url).toBe('udp://siem.example.com:514');
		expect(body.settings).toEqual({ format: 'json', facility: 13, app_name: 'neodesk' });
	});

	test('the form refuses what the server would refuse', () => {
		const ok = { ...formFor(null), name: 'x', host: 'siem' };
		expect(formErrors(ok)).toEqual({});
		expect(formErrors({ ...ok, name: ' ' }).name).toBe('auditforward.error_name');
		expect(formErrors({ ...ok, name: 'x'.repeat(81) }).name).toBe('auditforward.error_name');
		expect(formErrors({ ...ok, host: '' }).host).toBe('auditforward.error_host_empty');
		expect(formErrors({ ...ok, host: 'siem/x' }).host).toBe('auditforward.error_host');
		expect(formErrors({ ...ok, port: '0' }).port).toBe('auditforward.error_port');
		expect(formErrors({ ...ok, port: '65536' }).port).toBe('auditforward.error_port');
		expect(formErrors({ ...ok, port: '' }).port).toBeUndefined();
		expect(formErrors({ ...ok, events: [] }).events).toBe('auditforward.error_events');
		expect(formErrors({ ...ok, appName: 'neo desk' }).appName).toBe('auditforward.error_app_name');
		expect(formErrors({ ...ok, hostname: 'a'.repeat(256) }).hostname).toBe('auditforward.error_hostname');
		expect(formErrors({ ...ok, caPem: 'not a certificate' }).caPem).toBe('auditforward.error_ca_pem');
		// Certificates of a UDP form are never sent, so they aren't checked
		expect(formErrors({ ...ok, scheme: 'udp', caPem: 'x' }).caPem).toBeUndefined();
	});

	test("the server's refusals land on their fields", () => {
		expect(fieldOfCode('invalid_url')).toBe('host');
		expect(fieldOfCode('invalid_name')).toBe('name');
		expect(fieldOfCode('invalid_events')).toBe('events');
		expect(fieldOfCode('invalid_settings')).toBeNull();
		expect(fieldOfCode(null)).toBeNull();
	});
});

describe('events and facility', () => {
	test('other events leave out the audit log, the sign-ins and the test', () => {
		expect(
			otherEvents(['alert.raised', 'audit.entry', 'signin.failed', 'device.online', 'webhook.test'])
		).toEqual(['alert.raised', 'device.online']);
	});

	test('an event is named in words, or as its type when the language has none', () => {
		const t = (k: string) =>
			k === 'auditforward.event_signin_second_factor_failed' ? 'Second factor failed' : k;
		expect(eventLabel('signin.second_factor_failed', t)).toBe('Second factor failed');
		expect(eventLabel('thing.new', t)).toBe('thing.new');
		// events this tab has no words for take those of Settings › Integrations
		expect(eventLabel('workflow.alert', t)).toBe('Workflow alert');
	});

	test('facilities carry their RFC 5424 names', () => {
		expect(facilityLabel(13)).toBe('13 (log audit)');
		expect(facilityLabel(10)).toBe('10 (authpriv)');
		expect(facilityLabel(23)).toBe('23 (local7)');
	});
});

describe('target state', () => {
	test('off, off for a reason, failing, delivering, waiting', () => {
		expect(targetState(target({ enabled: false }))).toBe('off');
		expect(targetState(target({ enabled: false, disabled_reason: 'failures' }))).toBe('off_failures');
		expect(targetState(target({ failures: 3, failing_since: 100, last_success_at: 50 }))).toBe('failing');
		expect(targetState(target({ last_success_at: 200, last_failure_at: 100 }))).toBe('delivering');
		expect(targetState(target())).toBe('waiting');
	});

	test('failing since the first failure, delivering since the last success', () => {
		expect(stateSince(target({ failures: 2, failing_since: 100, last_failure_at: 300 }))).toBe(100);
		expect(stateSince(target({ last_success_at: 500 }))).toBe(500);
		expect(stateSince(target())).toBe(0);
	});
});

describe('hash chain problem', () => {
	const strings: Record<string, string> = {
		'auditforward.reason_changed': 'Entry {id} (chain number {seq}) was changed.',
		'auditforward.reason_missing_before': 'The entry before entry {id} is missing.',
		'auditforward.reason_account_changed': 'Entry {id} names another account.',
		'auditforward.reason_out_of_order': 'Entry {id} has number {seq} out of order.',
		'auditforward.reason_other': 'Entry {id} does not fit: {message}'
	};
	const t = (k: string, p: Record<string, string | number> = {}) =>
		(strings[k] ?? k).replace(/\{(\w+)\}/g, (_, n: string) => String(p[n] ?? ''));
	const problem = (reason: string) => ({
		id: 41,
		seq: 40,
		reason,
		message: 'Entry 41 was changed after sealing.'
	});

	test('each reason is its own sentence that names the entry', () => {
		expect(problemText(problem('changed'), t)).toBe('Entry 41 (chain number 40) was changed.');
		expect(problemText(problem('missing_before'), t)).toBe('The entry before entry 41 is missing.');
		expect(problemText(problem('account_changed'), t)).toBe('Entry 41 names another account.');
		expect(problemText(problem('out_of_order'), t)).toBe('Entry 41 has number 40 out of order.');
	});

	test("a reason this console doesn't know keeps the server's sentence", () => {
		expect(problemText(problem('new_reason'), t)).toBe(
			'Entry 41 does not fit: Entry 41 was changed after sealing.'
		);
		expect(problemText(problem('new_reason'), (k) => k)).toBe('Entry 41 was changed after sealing.');
	});
});

describe('retention days', () => {
	test('a whole number from 0 to the maximum', () => {
		expect(parseDays('0', 3650)).toBe(0);
		expect(parseDays(' 90 ', 3650)).toBe(90);
		expect(parseDays('3650', 3650)).toBe(3650);
		expect(parseDays('3651', 3650)).toBeNull();
		expect(parseDays('-1', 3650)).toBeNull();
		expect(parseDays('1.5', 3650)).toBeNull();
		expect(parseDays('', 3650)).toBeNull();
	});
});

describe('Security audit page', () => {
	test('?tab=forwarding opens Forwarding', () => {
		expect(auditTab('forwarding')).toBe('forwarding');
	});
});

describe('chain check request', () => {
	beforeEach(() => {
		vi.stubGlobal('location', new URL('https://console.test/security-audit'));
	});
	afterEach(() => vi.unstubAllGlobals());

	const reply = (body: unknown, status: number) =>
		vi.stubGlobal(
			'fetch',
			vi.fn(
				async () =>
					new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
			)
		);

	test('a whole chain answers its report', async () => {
		reply(
			{
				success: true,
				data: {
					ok: true,
					checked: 12,
					sealed: 1,
					first_seq: 1,
					last_seq: 12,
					anchor: { seq: 0, hash: '' },
					head: { seq: 12, hash: 'ab12' }
				}
			},
			200
		);
		const r = await verifyAudit();
		expect(r.ok).toBe(true);
		expect(r.checked).toBe(12);
		expect(r.head).toEqual({ seq: 12, hash: 'ab12' });
	});

	test('a broken chain (409 audit_chain_broken) is a report with the problem, not an error', async () => {
		reply(
			{
				success: false,
				error: 'Entry 5 was changed.',
				code: 'audit_chain_broken',
				data: {
					ok: false,
					checked: 4,
					head: { seq: 4, hash: 'cd' },
					problem: { id: 5, seq: 5, reason: 'changed', message: 'Entry 5 was changed.' }
				}
			},
			409
		);
		const r = await verifyAudit();
		expect(r.ok).toBe(false);
		expect(r.problem).toEqual({ id: 5, seq: 5, reason: 'changed', message: 'Entry 5 was changed.' });
	});

	test('any other refusal stays an error', async () => {
		reply({ success: false, error: 'The audit log of this server has no hash chain yet.' }, 503);
		await expect(verifyAudit()).rejects.toThrow('no hash chain yet');
	});
});

describe('file names', () => {
	test('a target sends them only when switched on, and a change of the switch is a change', () => {
		const off = formFor(target());
		expect(off.fileNames).toBe(false);
		expect(createBody(off).settings).not.toHaveProperty('include_file_names');
		const on = { ...off, fileNames: true };
		expect(createBody(on).settings.include_file_names).toBe(true);
		expect(patchBody(target(), on).settings?.include_file_names).toBe(true);
		const saved = target({ settings: { format: 'json', facility: 13, include_file_names: true } });
		expect(formFor(saved).fileNames).toBe(true);
		expect(patchBody(saved, formFor(saved))).toEqual({});
		expect(patchBody(saved, { ...formFor(saved), fileNames: false }).settings).not.toHaveProperty(
			'include_file_names'
		);
	});
});
