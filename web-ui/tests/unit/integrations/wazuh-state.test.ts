// @vitest-environment node
import { describe, expect, it } from 'vitest';
import { stateStatuses } from '#lib/api/wazuh-state.ts';
import { addable, defaultBoard, visibleTo } from '#lib/dashboard/model.ts';
import {
	clientPolicyWaiting,
	earlierClientPolicy,
	fieldChanges,
	fieldConfirmation,
	inventoryCounts,
	listQuery,
	listOffset,
	referenceLinks,
	stateView,
	stillLinked
} from '#lib/integrations/wazuh/device-state.ts';

describe('Wazuh device state', () => {
	it("says NeoDesk's policy waits for the agent's next scan only while Wazuh lists none or an earlier version", () => {
		const file = 'neodesk-client-440fb9ec.yml';
		const states = ['', 'current', 'earlier', 'not_listed'] as const;
		expect(states.map((r) => clientPolicyWaiting({ sca_policy_file: file, sca_policy_results: r }))).toEqual([
			false,
			false,
			true,
			true
		]);
		expect(clientPolicyWaiting({ sca_policy_file: '', sca_policy_results: 'not_listed' })).toBe(false);
	});

	it("marks only NeoDesk's own policy as an earlier version's results", () => {
		const earlier = {
			sca_policy_file: 'neodesk-client-440fb9ec.yml',
			sca_policy_results: 'earlier' as const
		};
		expect(earlierClientPolicy(earlier, 'neodesk_client')).toBe(true);
		expect(earlierClientPolicy(earlier, 'cis_ubuntu24-04')).toBe(false);
		expect(earlierClientPolicy({ ...earlier, sca_policy_results: 'current' }, 'neodesk_client')).toBe(false);
	});

	it('gives each server state exactly one view and reserves setup instructions for administrators', () => {
		const views = stateStatuses.map((status) => stateView(status, true));
		expect(views).toEqual([
			'data',
			'sync_disabled',
			'no_indexer_login',
			'version_unknown',
			'unsupported_version',
			'manager_agent',
			'manager_unknown',
			'awaiting_sync',
			'index_missing',
			'no_scan',
			'not_linked',
			'connection_required',
			'policy_missing',
			'link_changed',
			'error'
		]);
		expect(stateView('sync_disabled', false)).toBe('hidden');
		expect(stateView('index_missing', false)).toBe('hidden');
		expect(stateView('connection_required', false)).toBe('connection_required');
		expect(stateView('link_changed', false)).toBe('link_changed');
	});

	const visible = [
		'wazuh_critical_vulnerabilities',
		'wazuh_high_vulnerabilities',
		'wazuh_sca_score',
		'wazuh_serial_number'
	];

	it('maps selected device fields and discloses only newly added fields the server names', () => {
		expect(fieldChanges([], ['agents'], visible)).toEqual({
			add: ['wazuh_agent', 'wazuh_agent_version', 'wazuh_agent_outdated'],
			release: [],
			disclosed: []
		});
		expect(fieldChanges(['wazuh_agent', 'wazuh_sca_score'], ['agents', 'sca', 'serial'], visible)).toEqual({
			add: ['wazuh_agent_version', 'wazuh_agent_outdated', 'wazuh_serial_number'],
			release: [],
			disclosed: ['wazuh_serial_number']
		});
		expect(fieldChanges(['wazuh_critical_vulnerabilities', 'wazuh_sca_score'], ['sca'], visible)).toEqual({
			add: [],
			release: ['wazuh_critical_vulnerabilities'],
			disclosed: []
		});
		// A field the server does not name needs no disclosure
		expect(fieldChanges([], ['serial'], []).disclosed).toEqual([]);
		// A partly kept agent pair stays as it is until the administrator ticks it
		expect(fieldChanges(['wazuh_agent'], ['high'], visible, true)).toEqual({
			add: ['wazuh_high_vulnerabilities'],
			release: [],
			disclosed: ['wazuh_high_vulnerabilities']
		});
	});

	it('asks before saving a disclosure or a release and names the disclosed fields', () => {
		const translate = (key: string, vars?: Record<string, string>) =>
			vars ? `${key}(${Object.values(vars).join('|')})` : key;
		const list = (items: string[]) => items.join(' & ');
		expect(
			fieldConfirmation({ add: ['wazuh_agent'], release: [], disclosed: [] }, translate, list)
		).toBeNull();
		expect(
			fieldConfirmation(
				{
					add: ['wazuh_critical_vulnerabilities', 'wazuh_serial_number'],
					release: [],
					disclosed: ['wazuh_critical_vulnerabilities', 'wazuh_serial_number']
				},
				translate,
				list
			)
		).toEqual({
			title: 'wazuh_state.field_confirm',
			message: 'wazuh_state.visible_to_device_view(wazuh_state.field_critical & wazuh_state.serial)',
			danger: false
		});
		expect(
			fieldConfirmation(
				{ add: ['wazuh_sca_score'], release: ['wazuh_agent'], disclosed: ['wazuh_sca_score'] },
				translate,
				list
			)
		).toEqual({
			title: 'wazuh_state.field_confirm',
			message: 'wazuh_state.visible_to_device_view(wazuh_state.field_sca) wazuh_state.release_fields',
			danger: true
		});
		expect(
			fieldConfirmation({ add: [], release: ['wazuh_sca_score'], disclosed: [] }, translate, list)
		).toEqual({
			title: 'wazuh_agents.release_title',
			message: 'wazuh_state.release_fields',
			danger: true
		});
	});

	it('shows hotfixes only for a Windows agent or when Wazuh reports any', () => {
		const inventory = {
			serial_number: '',
			mac_addresses: [],
			hotfix_count: 0,
			service_count: 12,
			user_count: null,
			browser_extension_count: 0
		};
		expect(inventoryCounts(inventory, 'ubuntu')).toEqual([
			['services', 12],
			['users', null],
			['browser-extensions', 0]
		]);
		expect(inventoryCounts(inventory, 'Windows')[0]).toEqual(['hotfixes', 0]);
		expect(inventoryCounts({ ...inventory, hotfix_count: 3 }, '')[0]).toEqual(['hotfixes', 3]);
	});

	it('keeps an open list while only the agent revision moves', () => {
		const source = { connection_id: 'c1', agent_id: '001', agent_version: 'row-a:4' };
		expect(stillLinked([{ ...source, agent_version: 'row-a:9' }], source)).toBe(true);
		expect(stillLinked([{ ...source, agent_version: 'row-b:4' }], source)).toBe(false);
		expect(stillLinked([{ ...source, agent_id: '002' }], source)).toBe(false);
		expect(stillLinked([{ ...source, connection_id: 'c2' }], source)).toBe(false);
		expect(stillLinked([], source)).toBe(false);
	});

	it('submits one list page for the chosen connection and resets when a filter is applied', () => {
		expect(
			listQuery({ kind: 'vulnerabilities' }, 'second', 25, { severity: 'critical', search: ' CVE-2026 ' })
		).toEqual({ connection_id: 'second', offset: 25, limit: 25, severity: 'critical', search: 'CVE-2026' });
		expect(listQuery({ kind: 'sca', policy: 'baseline' }, 'first', 0, { result: 'not_applicable' })).toEqual({
			connection_id: 'first',
			offset: 0,
			limit: 25,
			result: 'not_applicable'
		});
		expect(listOffset({ offset: 25, limit: 25, has_more: true }, 1)).toBe(50);
		expect(listOffset({ offset: 25, limit: 25, has_more: false }, 1)).toBe(25);
		expect(listOffset({ offset: 25, limit: 25, has_more: false }, -1)).toBe(0);
	});

	it('renders up to four valid external HTTPS references', () => {
		const urls = ['https://a.example/1', 'https://a.example/2', 'https://b.example/3', 'https://c.example/4'];
		expect(
			referenceLinks([
				'http://a.example',
				'javascript:alert(1)',
				'//a.example',
				'https://user@a.example',
				urls[0]!,
				...urls,
				'https://a.example/5'
			])
		).toEqual(urls);
	});

	it('offers the most vulnerable devices widget only with device.security_view and a vulnerability sync', () => {
		const board = defaultBoard('Overview');
		const security = (permission: string) =>
			permission === 'device.security_view' || permission === 'device.view';
		const offered = (can: (permission: string) => boolean, syncing: boolean) =>
			addable(board, can, false, syncing).some((kind) => kind.type === 'wazuh-vulnerable');
		expect(offered(security, true)).toBe(true);
		expect(offered(security, false)).toBe(false);
		expect(offered((permission) => permission === 'device.view', true)).toBe(false);
		// A board that has it already hides it again when the sync stops
		const placed = { id: 'w1', type: 'wazuh-vulnerable', size: 'm' } as const;
		expect(visibleTo(placed, security, false, true)).toBe(true);
		expect(visibleTo(placed, security, false, false)).toBe(false);
	});
});
