// @vitest-environment node
import fs from 'node:fs';
import path from 'node:path';
import { describe, expect, it } from 'vitest';
import {
	importLimits,
	importStates,
	raiseStates,
	type AlertImport,
	type AlertPollResult
} from '#lib/api/wazuh-alerts.ts';
import { formatPrefs } from '#lib/i18n/prefs.svelte.ts';
import { addable, defaultBoard, visibleTo } from '#lib/dashboard/model.ts';
import {
	alertFilters,
	alertsHref,
	dataText,
	importChanges,
	importInputs,
	importValues,
	invalidSettings,
	levelBand,
	localInput,
	offerWazuhType,
	pageOffset,
	pollCounts,
	pollOutcome,
	raiseText,
	rfc3339,
	stateView,
	stateViews,
	switchesOn,
	wazuhRulePart,
	wazuhRuleValues
} from '#lib/integrations/wazuh/alerts.ts';
import { wazuhAlertHref } from '#lib/integrations/wazuh/agents.ts';
import { ruleBody, ruleValues } from '#lib/rules/automation.ts';

const server = path.resolve(__dirname, '../../../../neodesk-server');
const goSource = (file: string) => fs.readFileSync(path.join(server, file), 'utf8');
const en = JSON.parse(fs.readFileSync(path.join(server, 'console/static/files/lang/en.json'), 'utf8'));

function stored(over: Partial<AlertImport> = {}): AlertImport {
	return {
		connection_id: 'wzc_a',
		enabled: false,
		min_level: 7,
		keep_days: 30,
		backfill_hours: 0,
		reach_minutes: 60,
		state: 'off',
		reason: '',
		stalled_since_at: 0,
		last_run_at: 0,
		last_ok_at: 0,
		start_at: 0,
		live_at: 0,
		read_up_to_at: 0,
		lag_seconds: 0,
		last_error: '',
		reread_lag_seconds: 0,
		imported_count: 0,
		collapsed_count: 0,
		about_neodesk_count: 0,
		unreadable_count: 0,
		skipped_foreign_count: 0,
		late_count: 0,
		raised_count: 0,
		work_waiting_count: 0,
		work_failed_count: 0,
		pending_count: 0,
		row_count: 0,
		capped_at: 0,
		...over
	};
}

describe('Wazuh alert import', () => {
	it('knows every state the server answers, and gives each its own sentence', () => {
		// Every file of the import (alerts_*.go), and every assignment: a
		// state set through a named constant would pass unseen, so it must
		// be a literal
		const dir = path.join(server, 'console/wazuh');
		const go = fs
			.readdirSync(dir)
			.filter((f) => f.startsWith('alerts') && f.endsWith('.go') && !f.endsWith('_test.go'))
			.map((f) => fs.readFileSync(path.join(dir, f), 'utf8'))
			.join('\n');
		const reader = go.match(/func \(s \*Service\) readerState\([\s\S]*?\n}\n/)?.[0] ?? '';
		const sets = [...reader.matchAll(/\breturn ([^\n]+)/g)]
			.map((m) => (m[1] ?? '').trim())
			.filter((rhs) => rhs !== '"", "", err');
		expect(sets.filter((rhs) => !/^"[a-z_]+"/.test(rhs))).toEqual([]);
		const fromGo = sets.map((rhs) => rhs.match(/^"([a-z_]+)"/)?.[1] ?? '');
		expect(fromGo.length).toBeGreaterThan(10);
		expect([...new Set(fromGo)].sort()).toEqual([...importStates].sort());
		const keys = importStates.map((s) => stateViews[s]?.key);
		expect(new Set(keys).size).toBe(importStates.length);
		for (const key of keys) {
			const [prefix = '', name = ''] = key.split('.');
			expect(en[prefix]?.[name], key).toBeTruthy();
		}
		// A stalled reader says since when and why; a failing one why
		expect(stateView('stalled')).toMatchObject({ since: true, reason: true, tone: 'danger' });
		expect(stateView('failing').reason).toBe(true);
		// Read now only where a run can read
		expect(importStates.filter((s) => !stateView(s).poll)).toEqual([
			'off',
			'no_indexer',
			'no_agents',
			'no_group'
		]);
	});

	it('links an alert to the dashboard in the form the dashboard check opens', () => {
		const alert = {
			dashboard_url: 'https://wazuh.example.org/',
			alert_id: '1798031768.12',
			manager: 'master-node',
			occurred_at: Date.UTC(2026, 11, 23, 13, 16, 8, 581)
		};
		const form = fs.readFileSync(path.join(server, '../contrib/wazuh/dashboards/alert-link.txt'), 'utf8');
		const values: Record<string, string> = {
			dashboard: 'https://wazuh.example.org',
			alert_id: alert.alert_id,
			manager: alert.manager,
			from: '2026-12-23T13:15:08.581Z',
			to: '2026-12-23T13:17:08.581Z'
		};
		expect(decodeURIComponent(wazuhAlertHref(alert))).toBe(
			form.trim().replace(/\{(\w+)\}/g, (_, name: string) => values[name] ?? '')
		);
		expect(wazuhAlertHref({ ...alert, dashboard_url: '' })).toBe('');
		expect(wazuhAlertHref({ ...alert, alert_id: '' })).toBe('');
		expect(wazuhAlertHref({ ...alert, dashboard_url: 'javascript:alert(1)' })).toBe('');
	});

	it('knows every raise state the server answers, each in words', () => {
		const go = goSource('console/wazuh/alerts_list.go');
		const map = go.match(/var raiseStates = map\[int\]string\{([^}]*)\}/)?.[1] ?? '';
		const fromGo = [...map.matchAll(/"([a-z_]+)"/g)].map((m) => m[1]);
		expect(fromGo.sort()).toEqual([...raiseStates].sort());
		for (const s of raiseStates.filter((s) => s !== 'none'))
			expect(en.wazuh_alerts[`raise_${s}`], s).toBeTruthy();
		// A row not for the rules names the one reason that applies
		const none = { raise_state: 'none' as const, own_event: false, live: true };
		const reasons = [
			raiseText({ ...none, own_event: true }),
			raiseText({ ...none, live: false }),
			raiseText(none)
		];
		expect(reasons).toEqual([
			'wazuh_alerts.raise_none_own',
			'wazuh_alerts.raise_none_backfill',
			'wazuh_alerts.raise_none_feed'
		]);
		for (const key of reasons) expect(en.wazuh_alerts[key.split('.')[1] ?? ''], key).toBeTruthy();
		expect(raiseText({ ...none, raise_state: 'done', own_event: true })).toBe('wazuh_alerts.raise_done');
	});

	it("keeps the settings to the server's limits", () => {
		const go = goSource('console/wazuh/alerts_list.go');
		expect(go).toContain('"The minimum level is a number from 0 to 16."');
		expect(go).toContain('"Imported alerts are kept from 1 to 365 days."');
		expect(go).toContain('"A switch-on reads from 0 to 24 hours back."');
		expect(go).toContain('"The reader rereads from 1 to 1440 minutes back."');
		expect(importLimits).toEqual({
			min_level: [0, 16],
			keep_days: [1, 365],
			backfill_hours: [0, 24],
			reach_minutes: [1, 1440]
		});
		const ok = importValues(stored());
		expect(invalidSettings(ok)).toEqual([]);
		expect(invalidSettings({ ...ok, min_level: 17 })).toEqual(['min_level']);
		expect(invalidSettings({ ...ok, keep_days: 0, backfill_hours: 25 })).toEqual([
			'keep_days',
			'backfill_hours'
		]);
		expect(invalidSettings({ ...ok, reach_minutes: 1441 })).toEqual(['reach_minutes']);
		expect(invalidSettings({ ...ok, reach_minutes: 2.5 })).toEqual(['reach_minutes']);
		expect(invalidSettings({ ...ok, keep_days: null })).toEqual(['keep_days']);
		expect(
			invalidSettings({ ...ok, min_level: 0, keep_days: 365, backfill_hours: 24, reach_minutes: 1 })
		).toEqual([]);
	});

	it('sends only what changed and asks before switching the import on', () => {
		const s = stored();
		expect(importChanges(s, importValues(s))).toBeNull();
		expect(importChanges(s, { ...importValues(s), keep_days: 14 })).toEqual({ keep_days: 14 });
		const on = { ...importValues(s), enabled: true, min_level: 10 };
		expect(importChanges(s, on)).toEqual({ enabled: true, min_level: 10 });
		expect(switchesOn(s, on)).toBe(true);
		expect(switchesOn(stored({ enabled: true }), on)).toBe(false);
		expect(switchesOn(stored({ enabled: true }), { ...on, enabled: false })).toBe(false);
	});

	it('reads its state again when the connection changes what the reader depends on', () => {
		const base = {
			enabled: true,
			sync: { agents: true },
			agent_group: 'neodesk',
			indexer_url: 'https://indexer.example:9200',
			indexer_user: 'neodesk-read',
			setup_running: false,
			name: 'One'
		};
		const before = importInputs(base);
		const renamed = { ...base, name: 'Renamed' };
		expect(importInputs(renamed)).toBe(before);
		for (const changed of [
			{ ...base, enabled: false },
			{ ...base, sync: { agents: false } },
			{ ...base, agent_group: '' },
			{ ...base, indexer_url: '' },
			{ ...base, indexer_user: '' },
			{ ...base, setup_running: true }
		]) {
			expect(importInputs(changed)).not.toBe(before);
		}
	});

	it('says what one Read now run did, and nothing it did not', () => {
		const run: AlertPollResult = {
			new_count: 3,
			collapsed_count: 0,
			duplicate_count: 2,
			late_count: 0,
			neodesk_count: 1,
			unreadable_count: 0,
			skipped_foreign_count: 0,
			handed_count: 3,
			raised_count: 1,
			caught_up: true,
			behind: false,
			raising: false,
			not_reading: '',
			stalled: '',
			duration_ms: 40,
			error: ''
		};
		expect(pollCounts(run)).toEqual([
			['wazuh_alerts.run_new', 3],
			['wazuh_alerts.run_duplicates', 2],
			['wazuh_alerts.run_neodesk', 1],
			['wazuh_alerts.run_raised', 1]
		]);
		expect(pollOutcome(run)).toBe('wazuh_alerts.poll_caught_up');
		expect(pollOutcome({ ...run, behind: true })).toBe('wazuh_alerts.poll_behind');
		expect(pollOutcome({ ...run, not_reading: 'no manager' })).toBe('wazuh_alerts.poll_not_reading');
		expect(pollOutcome({ ...run, stalled: 'x' })).toBe('wazuh_alerts.poll_stalled');
		expect(pollOutcome({ ...run, error: 'x', stalled: 'x' })).toBe('wazuh_alerts.poll_failed');
	});
});

describe('Imported Wazuh alerts', () => {
	it('puts levels into the bands the server counts', () => {
		const go = goSource('console/wazuh/alerts_levels.go');
		expect(go).toMatch(/a\.level >= 15 THEN 3 WHEN a\.level >= 12 THEN 2 WHEN a\.level >= 7 THEN 1 ELSE 0/);
		expect(go).toMatch(/case 3:\s+b\.Critical[^]*case 2:\s+b\.High[^]*case 1:\s+b\.Medium/);
		expect([0, 6, 7, 11, 12, 14, 15, 16].map(levelBand)).toEqual([
			'low',
			'low',
			'medium',
			'medium',
			'high',
			'high',
			'critical',
			'critical'
		]);
	});

	it('pages forward and back without going past the ends', () => {
		expect(pageOffset({ offset: 0, limit: 25, total_count: 60 }, 1)).toBe(25);
		expect(pageOffset({ offset: 50, limit: 25, total_count: 60 }, 1)).toBe(50);
		expect(pageOffset({ offset: 25, limit: 25, total_count: 60 }, -1)).toBe(0);
		expect(pageOffset({ offset: 10, limit: 25, total_count: 60 }, -1)).toBe(0);
	});

	it('reads the filters from the address and leaves out what the server would refuse', () => {
		const params = new URLSearchParams({
			connection: 'wzc_a',
			device: 'PC3',
			min_level: '12',
			rule_id: '5710',
			group: 'authentication_failed',
			from: '2026-12-07T08:00:00Z',
			about_neodesk: 'no',
			linked: 'yes'
		});
		const f = alertFilters(params);
		expect(f).toEqual({
			connection_id: 'wzc_a',
			device_id: 'PC3',
			min_level: 12,
			rule_id: '5710',
			group: 'authentication_failed',
			from: '2026-12-07T08:00:00Z',
			to: undefined,
			about_neodesk: 'no',
			linked: 'yes'
		});
		expect(alertFilters(new URLSearchParams(alertsHref(f).split('?')[1]))).toEqual(f);
		const bad = alertFilters(
			new URLSearchParams({
				device: '<script>',
				min_level: '40',
				rule_id: '57a',
				group: 'a b',
				from: 'yesterday',
				about_neodesk: 'maybe',
				linked: '1'
			})
		);
		expect(Object.values(bad).every((v) => v === undefined)).toBe(true);
		expect(alertsHref()).toBe('/settings/wazuh/alerts');
	});

	it("takes and shows the filter's times on the account's clock, as the rows show theirs", () => {
		const before = formatPrefs.timeZone;
		try {
			for (const [zone, text] of [
				['Asia/Tokyo', '2026-12-07T17:00'],
				['America/New_York', '2026-12-07T03:00']
			] as const) {
				formatPrefs.timeZone = zone;
				expect(rfc3339(text)).toBe('2026-12-07T08:00:00Z');
				expect(localInput('2026-12-07T08:00:00Z')).toBe(text);
				expect(rfc3339('2026-12-07T08:00:00Z')).toBe('2026-12-07T08:00:00Z');
			}
		} finally {
			formatPrefs.timeZone = before;
		}
	});

	it('shows the data as indented text, and nothing for an empty object', () => {
		expect(dataText({})).toBe('');
		expect(dataText(null)).toBe('');
		expect(dataText({ srcip: '10.0.0.5', win: { eventdata: { targetUserName: '<b>x</b>' } } })).toBe(
			'{\n  "srcip": "10.0.0.5",\n  "win": {\n    "eventdata": {\n      "targetUserName": "<b>x</b>"\n    }\n  }\n}'
		);
	});
});

describe('The alert rule type "Wazuh alert"', () => {
	it('checks the fields as the server does', () => {
		const go = goSource('console/alerts/wazuh.go');
		expect(go).toContain('wazuhGroupPattern  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)');
		expect(go).toContain('wazuhRuleIDPattern = regexp.MustCompile(`^[0-9]{1,9}$`)');
		expect(go).toContain('wazuhMITREPattern  = regexp.MustCompile(`^T[0-9]{4}(\\.[0-9]{3})?$`)');
		expect(go).toContain('maxBrakePerHour = 10_000');
		const v = wazuhRuleValues(null);
		expect(v).toMatchObject({
			min_level: 7,
			brake_per_hour_count: 60,
			neodesk_events: false,
			unlinked: false
		});
		const ok = wazuhRulePart({
			...v,
			min_level: 12,
			groups: 'authentication_failed, sshd,sshd',
			rule_ids: '5710 5712',
			mitre_ids: 't1110.001',
			open_ticket: true
		});
		expect(ok).toEqual({
			ok: true,
			part: {
				min_level: 12,
				groups: ['authentication_failed', 'sshd'],
				rule_ids: ['5710', '5712'],
				mitre_ids: ['T1110.001'],
				unlinked: false,
				neodesk_events: false,
				open_ticket: true,
				brake_per_hour_count: 60,
				actions: []
			}
		});
		expect(wazuhRulePart({ ...v, min_level: 17 })).toEqual({ ok: false, field: 'min_level' });
		expect(wazuhRulePart({ ...v, rule_ids: '5710, abc' })).toEqual({
			ok: false,
			field: 'rule_ids',
			value: 'abc'
		});
		expect(wazuhRulePart({ ...v, groups: 'a/b' })).toEqual({ ok: false, field: 'groups', value: 'a/b' });
		expect(wazuhRulePart({ ...v, mitre_ids: 'T11' })).toEqual({
			ok: false,
			field: 'mitre_ids',
			value: 'T11'
		});
		expect(wazuhRulePart({ ...v, rule_ids: Array.from({ length: 51 }, (_, i) => i).join(',') })).toEqual({
			ok: false,
			field: 'rule_ids'
		});
		expect(wazuhRulePart({ ...v, brake_per_hour_count: 0 })).toEqual({
			ok: false,
			field: 'brake_per_hour_count'
		});
		expect(wazuhRulePart({ ...v, brake_per_hour_count: 10_001 })).toEqual({
			ok: false,
			field: 'brake_per_hour_count'
		});
	});

	it('takes the rule actions the server takes, an isolation always with its end', () => {
		const go = goSource('console/alerts/wazuh.go');
		for (const name of ['end_sessions', 'block_sessions', 'lock_screen', 'isolate'])
			expect(go).toContain(`"${name}":`);
		const stored = wazuhRuleValues({
			actions: [{ action: 'isolate', until_hours: 6, dry_run: true }],
			actions_by: 'alice'
		});
		expect(stored.actions.isolate).toEqual({ on: true, dry_run: true });
		expect(stored.isolate_hours).toBe(6);
		const v = wazuhRuleValues(null);
		v.actions.lock_screen.on = true;
		v.actions.isolate.on = true;
		const ok = wazuhRulePart(v);
		expect(ok.ok && ok.part.actions).toEqual([
			{ action: 'lock_screen' },
			{ action: 'isolate', until_hours: 4 }
		]);
		expect(ok.ok && 'actions_by' in ok.part).toBe(false);
		for (const h of [0, 25, null])
			expect(wazuhRulePart({ ...v, isolate_hours: h })).toEqual({ ok: false, field: 'isolate_hours' });
		// An action switched off sends nothing, whatever its hours say
		v.actions.isolate.on = false;
		const off = wazuhRulePart({ ...v, isolate_hours: null });
		expect(off.ok && off.part.actions).toEqual([{ action: 'lock_screen' }]);
		// A block carries its own end, like an isolation
		const blocked = wazuhRuleValues({ actions: [{ action: 'block_sessions', until_hours: 3 }] });
		expect(blocked.block_hours).toBe(3);
		const b = wazuhRulePart(blocked);
		expect(b.ok && b.part.actions).toEqual([{ action: 'block_sessions', until_hours: 3 }]);
		expect(wazuhRulePart({ ...blocked, block_hours: 30 })).toEqual({ ok: false, field: 'block_hours' });
		expect(go).toContain(`a.Action != "block_sessions"`);
	});

	it('saves a rule that compares gte its lowest level and carries its Wazuh part', () => {
		const values = {
			...ruleValues(null),
			name: 'Brute force',
			condition_type: 'wazuh_alert',
			condition_value: null,
			scope_device_id: 'PC3',
			wazuh: { ...wazuhRuleValues(null), min_level: 10, unlinked: true }
		};
		const check = ruleBody(values);
		expect(check.ok).toBe(true);
		if (!check.ok) return;
		expect(check.body).toMatchObject({
			condition_type: 'wazuh_alert',
			condition_op: 'gte',
			condition_value: 10,
			scope_device_id: null,
			wazuh: { min_level: 10, unlinked: true, groups: [], brake_per_hour_count: 60 }
		});
		expect(ruleBody({ ...values, wazuh: { ...values.wazuh, rule_ids: 'x' } })).toEqual({
			ok: false,
			field: 'wazuh',
			wazuh: 'rule_ids',
			value: 'x'
		});
		// A stored rule's part fills the form
		const fromRule = ruleValues({
			id: '4',
			name: 'Level 12',
			condition_type: 'wazuh_alert',
			wazuh: {
				min_level: 12,
				groups: ['sshd'],
				rule_ids: [],
				mitre_ids: [],
				unlinked: true,
				brake_per_hour_count: 30
			}
		} as unknown as Parameters<typeof ruleValues>[0]);
		expect(fromRule.wazuh).toMatchObject({
			min_level: 12,
			groups: 'sshd',
			unlinked: true,
			brake_per_hour_count: 30
		});
	});

	it('is offered when a connection imports alerts, and stays for a rule that already is one', () => {
		expect(offerWazuhType(true, undefined)).toBe(true);
		expect(offerWazuhType(false, undefined)).toBe(false);
		expect(offerWazuhType(false, 'cpu_usage')).toBe(false);
		expect(offerWazuhType(false, 'wazuh_alert')).toBe(true);
	});
});

describe('The dashboard widget "Wazuh alerts by level"', () => {
	it('is offered only with device.security_view and a connection that imports alerts', () => {
		const board = defaultBoard('Overview');
		const security = (p: string) => p === 'device.security_view' || p === 'device.view';
		const offered = (can: (p: string) => boolean, importing: boolean) =>
			addable(board, can, false, false, importing).some((kind) => kind.type === 'wazuh-alerts');
		expect(offered(security, true)).toBe(true);
		expect(offered(security, false)).toBe(false);
		expect(offered((p) => p === 'device.view', true)).toBe(false);
		const placed = { id: 'w1', type: 'wazuh-alerts', size: 'm' } as const;
		expect(visibleTo(placed, security, false, false, true)).toBe(true);
		expect(visibleTo(placed, security, false, false, false)).toBe(false);
	});
});
