<!--
  Alerts and automation (/automation, ?tab=alerts|commands|maintenance|responses).
  Four tabs: alert rules (create, edit, enable or disable, delete), the
  alerts they raised (filter by severity, show the ones a maintenance
  window held, acknowledge), remote commands (send, read the result) and
  maintenance windows (the running and upcoming ones; create, edit, end
  now, extend, delete). Each tab loads its list when it opens.

  Who: server.config, for the page route and every call (command payloads
  and results come from scripts run on devices); the commands tab also
  needs device.connect; its list and sending need what the fleet asks for
  a task, since each command goes to its device as one: org.manage_devices
  and the Scheduled tasks section (read to list, write to send). Without
  them the tab says so and offers no Send command. The maintenance tab
  needs device.view and its changes org.manage_devices. Other roles get the 403 text and the page asks the
  server for nothing.
-->
<script lang="ts">
	import { tick, untrack } from 'svelte';
	import { page } from '$app/state';
	import { replaceState } from '$app/navigation';
	import {
		acknowledgeAlert,
		deleteRule,
		heldAlertsExist,
		listAlerts,
		listCommands,
		listRules,
		listSnoozes,
		muteRule,
		pauseRule,
		resumeRule,
		updateRule,
		type Alert,
		type AlertRule,
		type Command,
		type Snooze
	} from '#lib/api/automation.ts';
	import { allRuleChannels, channelsOutside, listChannels, type ChannelName } from '#lib/api/channels.ts';
	import { getServerStatus } from '#lib/api/dashboard.ts';
	import {
		deleteWindow,
		endWindow,
		extendWindow,
		listWindows,
		type MaintenanceWindow
	} from '#lib/api/maintenance.ts';
	import {
		canEnd,
		canExtend,
		devicesText,
		EXTEND_MINUTES,
		lengthText,
		listed,
		refusalText,
		runText,
		scheduleText,
		scopeSummary,
		stateKey,
		stateTone
	} from '#lib/maintenance/model.ts';
	import { recipientSummary, unnamed } from '#lib/channels/model.ts';
	import { builtInRuleName, readingText } from '#lib/automation/reading.ts';
	import { ruleDescriptionText, ruleNameText } from '#lib/integrations/wazuh/alerts.ts';
	import { formatDateTime, formatNumber } from '#lib/i18n/format.ts';
	import { t, pluralKey, tn } from '#lib/i18n/i18n.svelte.ts';
	import {
		commandTone,
		DATE_FIELD_TYPE,
		isAcknowledged,
		labelFor,
		runsForApps,
		severityTone,
		tabFrom,
		truncate,
		urlForTab,
		type AutomationTab
	} from '#lib/rules/automation.ts';
	import { quietSummary } from '#lib/maintenance/quiet-hours.ts';
	import {
		snoozeQuestion,
		snoozeStatus,
		type SnoozeAnswer,
		type SnoozeQuestion
	} from '#lib/maintenance/rule-snooze.ts';
	import SnoozeDialog from '#lib/maintenance/SnoozeDialog.svelte';
	import { onRefresh, setPageTitle } from '#lib/shell/page.svelte.ts';
	import NoAccess from '#lib/shell/NoAccess.svelte';
	import { can, canWrite, sectionLevel } from '#lib/state/session.svelte.ts';
	import BooleanStatus from '#lib/ui/BooleanStatus.svelte';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import CountLine from '#lib/ui/CountLine.svelte';
	import Empty from '#lib/ui/Empty.svelte';
	import MenuButton from '#lib/ui/MenuButton.svelte';
	import MenuDivider from '#lib/ui/MenuDivider.svelte';
	import MenuItem from '#lib/ui/MenuItem.svelte';
	import ReadOnlyHint from '#lib/ui/ReadOnlyHint.svelte';
	import SegmentedFilter from '#lib/ui/SegmentedFilter.svelte';
	import ShareBar from '#lib/ui/ShareBar.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Table from '#lib/ui/Table.svelte';
	import Tabs from '#lib/ui/Tabs.svelte';
	import ResponsesTab from './ResponsesTab.svelte';
	import Tag from '#lib/ui/Tag.svelte';
	import Time from '#lib/ui/Time.svelte';
	import ValueCopy from '#lib/ui/ValueCopy.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import type { Column } from '#lib/ui/table.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import CommandDialog from './CommandDialog.svelte';
	import CommandSheet from './CommandSheet.svelte';
	import DeviceMutes from './DeviceMutes.svelte';
	import LongOffHint from './LongOffHint.svelte';
	import MaintenanceSheet from './MaintenanceSheet.svelte';
	import RuleSheet from './RuleSheet.svelte';

	$effect(() => setPageTitle(t('nav.automation')));

	const allowed = $derived(can('server.config'));
	/** Remote commands also need device.connect: a server admin keeps rules and alerts only */
	const canCommand = $derived(allowed && can('device.connect'));
	/** Commands are fleet tasks: listed with org.manage_devices and the fleet section at read, sent at write */
	const fleetLevel = $derived(can('org.manage_devices') ? sectionLevel('fleet') : 'none');
	const canReadCommands = $derived(canCommand && fleetLevel !== 'none');
	const canSendCommands = $derived(canReadCommands && fleetLevel === 'write');
	/** Rules, acknowledging alerts and sending commands need Automation at write */
	const canEdit = $derived(canWrite('server.config'));
	/** Maintenance windows: listed with device.view, changed with org.manage_devices */
	const canMaintenance = $derived(allowed && can('device.view'));
	const canManageWindows = $derived(canMaintenance && canWrite('org.manage_devices'));
	const message = (err: unknown) => (err instanceof Error ? err.message : '');

	/* ── Tabs, kept in ?tab= ── */

	let tab = $state<AutomationTab>(
		untrack(() => tabFrom(page.url.searchParams.get('tab'), canCommand, canMaintenance))
	);

	function selectTab(id: string) {
		tab = tabFrom(id, canCommand, canMaintenance);
		// eslint-disable-next-line svelte/no-navigation-without-resolve -- this page's own URL with ?tab=
		replaceState(urlForTab(new URL(location.href), tab), page.state);
	}

	// Each tab loads its list when it opens (again on every switch, as before)
	$effect(() => {
		if (!allowed) return;
		const current = tab;
		untrack(() => load(current));
	});
	$effect(() =>
		onRefresh(() => {
			if (allowed) load(tab);
		})
	);

	function load(which: AutomationTab) {
		if (which === 'rules') void loadRules();
		else if (which === 'alerts') void loadAlerts();
		else if (which === 'maintenance') void loadWindows();
		else if (which === 'responses')
			return; // the tab loads what it shows
		else if (canReadCommands) void loadCommands();
	}

	/* ── Rules ── */

	/* The intro names Wazuh alerts when a connection imports them */
	let wazuhImporting = $state(false);
	$effect(() => {
		const ctrl = new AbortController();
		getServerStatus(ctrl.signal)
			.then((status) => (wazuhImporting = !!status.wazuh_alert_import))
			.catch(() => {});
		return () => ctrl.abort();
	});

	let rules = $state.raw<AlertRule[]>([]);
	let rulesLoaded = $state(false);
	let rulesError = $state<string | null>(null);

	/** The channels by name and each rule's channels, for the recipients column; empty when they fail */
	let channelNames = $state.raw<ChannelName[]>([]);
	let ruleChannels = $state.raw<Record<string, string[]>>({});
	/** The rules' channels the account can't pick */
	let outsideIds = $state.raw<string[]>([]);
	let namesLoaded = false;

	async function loadRecipients() {
		try {
			const [names, map] = await Promise.all([
				namesLoaded ? Promise.resolve(channelNames) : listChannels(),
				allRuleChannels()
			]);
			channelNames = names;
			ruleChannels = map;
			namesLoaded = true;
			const missing = unnamed(names, [...new Set(Object.values(map).flat())]);
			outsideIds = missing.length ? await channelsOutside(missing) : [];
		} catch {
			// The column then shows the mail addresses only
		}
	}

	const recipientsOf = (r: AlertRule) =>
		recipientSummary(
			r.notify_emails,
			ruleChannels[r.id] ?? [],
			channelNames,
			{
				addresses: (count) => tn('channels.rules.addresses_one', 'channels.rules.addresses_many', count),
				deleted: t('channels.pick.deleted'),
				outside: t('channels.pick.outside')
			},
			outsideIds
		);

	async function loadRules() {
		void loadRecipients();
		void loadSnoozes();
		try {
			rules = await listRules();
			rulesError = null;
		} catch (err) {
			rulesError = `${t('automation.load_failed')} ${message(err)}`.trim();
		} finally {
			rulesLoaded = true;
		}
	}

	let ruleSheet = $state<{ rule: AlertRule | null } | null>(null);
	let ruleMenuFor = $state<string | null>(null);

	async function toggleRule(r: AlertRule) {
		const enable = !r.enabled;
		// Turning a rule off asks first whether a pause would do
		if (!enable) {
			snoozeAsk = { question: snoozeQuestion('turn_off', t, { rule: ruleNameText(r.name) }), rule: r };
			return;
		}
		try {
			await updateRule(r.id, { enabled: enable });
			toast.success(
				t(enable ? 'automation.rule_enabled_toast' : 'automation.rule_disabled_toast', {
					name: ruleNameText(r.name)
				})
			);
			void loadRules();
		} catch (err) {
			toast.error(`${t('automation.rule_save_failed')} ${message(err)}`.trim());
		}
	}

	/* ── Pause a rule, mute it for one device ── */

	/** The pauses and mutes that last; empty when they fail to load */
	let snoozes = $state.raw<Snooze[]>([]);

	async function loadSnoozes() {
		try {
			snoozes = await listSnoozes();
		} catch {
			// The status column still says which rules are paused or muted
		}
	}

	let snoozeAsk = $state.raw<{
		question: SnoozeQuestion;
		rule: { id: string; name: string };
		device?: string;
	} | null>(null);

	const snoozeTime = (at: string | number) => formatDateTime(at);

	async function answerSnooze(answer: SnoozeAnswer) {
		const ask = snoozeAsk;
		snoozeAsk = null;
		if (!ask) return;
		const { rule, device, question } = ask;
		try {
			if (answer === 'off') {
				await updateRule(rule.id, { enabled: false });
				toast.success(t('automation.rule_disabled_toast', { name: ruleNameText(rule.name) }));
			} else if (question.kind === 'mute' && device) {
				await muteRule(rule.id, device, answer);
				toast.success(
					t('maintenance.rule_muted_toast', {
						name: ruleNameText(rule.name),
						device,
						time: snoozeTime(answer.ends_at)
					})
				);
			} else {
				await pauseRule(rule.id, answer);
				toast.success(
					t('maintenance.rule_paused_toast', {
						name: ruleNameText(rule.name),
						time: snoozeTime(answer.ends_at)
					})
				);
			}
		} catch (err) {
			toast.error(`${t('automation.rule_save_failed')} ${message(err)}`.trim());
		}
		void loadRules();
	}

	async function resume(r: AlertRule) {
		try {
			await resumeRule(r.id);
			toast.success(t('maintenance.rule_resumed_toast', { name: ruleNameText(r.name) }));
		} catch (err) {
			toast.error(`${t('automation.rule_save_failed')} ${message(err)}`.trim());
		}
		void loadRules();
	}

	/** The name of an alert's rule; a built-in one's in the reader's language */
	const alertRuleName = (a: Alert) => builtInRuleName(a.rule_type, t) || ruleNameText(a.rule_name);

	function askMute(a: Alert) {
		if (!a.rule_id || !a.device_id) return;
		const name = alertRuleName(a) || a.rule_id;
		snoozeAsk = {
			question: snoozeQuestion('mute', t, { rule: name, device: a.device_id }),
			rule: { id: a.rule_id, name },
			device: a.device_id
		};
	}

	async function removeRule(r: AlertRule) {
		const ok = await confirm({
			title: t('automation.delete_rule'),
			message: t('automation.delete_rule_confirm', { name: ruleNameText(r.name) }),
			confirmLabel: t('automation.delete_rule_menu'),
			confirmIcon: ICONS.delete,
			danger: true
		});
		if (!ok) return;
		try {
			await deleteRule(r.id);
			toast.success(t('automation.rule_deleted', { name: ruleNameText(r.name) }));
			void loadRules();
		} catch (err) {
			toast.error(`${t('automation.rule_delete_failed')} ${message(err)}`.trim());
		}
	}

	const enabledRules = $derived(rules.filter((r) => r.enabled).length);
	// "3 rules, 2 enabled": two strings joined, the second with its own placeholder
	const rulesCountText = $derived(
		`${t(pluralKey('automation.rules_count_one', 'automation.rules_count_many', rules.length))}, ${t('automation.enabled_count').replace('{count}', '{enabled}')}`
	);

	const ruleColumns = $derived<Column<AlertRule>[]>([
		{
			id: 'name',
			label: t('automation.rule_name'),
			cell: ruleNameCell,
			primary: true,
			sortValue: (r) => ruleNameText(r.name).toLowerCase(),
			class: 'col-name'
		},
		{
			id: 'condition',
			label: t('automation.condition_type'),
			cell: conditionCell,
			sortValue: (r) => r.condition_type
		},
		{
			id: 'value',
			label: t('automation.condition_value'),
			cell: valueCell,
			align: 'num',
			sortValue: (r) => (r.condition_type === 'custom' ? null : r.condition_value)
		},
		{ id: 'severity', label: t('automation.severity'), cell: severityCell, sortValue: (r) => r.severity },
		{
			id: 'scope',
			label: t('automation.scope_device'),
			cell: scopeCell,
			sortValue: (r) => r.scope_device_id ?? ''
		},
		{
			id: 'recipients',
			label: t('channels.rules.section'),
			cell: recipientsCell,
			sortValue: (r) => recipientsOf(r).toLowerCase()
		},
		{
			id: 'enabled',
			label: t('automation.status'),
			cell: enabledCell,
			sortValue: (r) => (r.enabled ? 1 : 0)
		},
		{
			id: 'actions',
			label: t('common.actions'),
			labelHidden: true,
			cell: ruleActionsCell,
			align: 'actions'
		}
	]);

	/* ── Alerts ── */

	let alerts = $state.raw<Alert[]>([]);
	let alertsLoaded = $state(false);
	let alertsError = $state<string | null>(null);
	let severity = $state('');
	/** The alerts a maintenance window held are listed too (the server leaves them out by default) */
	let showHeld = $state(false);
	/** The list is empty only because the held alerts are left out */
	let heldHidden = $state(false);
	let alertSeq = 0;

	async function loadAlerts() {
		const mine = ++alertSeq;
		try {
			const list = await listAlerts(severity, showHeld);
			const hidden = !list.length && !showHeld && (await heldAlertsExist(severity).catch(() => false));
			if (mine !== alertSeq) return;
			alerts = list;
			heldHidden = hidden;
			alertsError = null;
		} catch (err) {
			if (mine !== alertSeq) return;
			alertsError = `${t('automation.load_failed')} ${message(err)}`.trim();
		} finally {
			if (mine === alertSeq) alertsLoaded = true;
		}
	}

	function setSeverity(next: string) {
		severity = next;
		void loadAlerts();
	}

	function setShowHeld(next: boolean) {
		showHeld = next;
		void loadAlerts();
	}

	let acking = $state<string | null>(null);
	let alertMenuFor = $state<string | null>(null);
	async function ack(a: Alert) {
		acking = a.id;
		let done = false;
		try {
			await acknowledgeAlert(a.id);
			toast.success(t('automation.alert_acknowledged'));
			await loadAlerts();
			done = true;
		} catch (err) {
			toast.error(`${t('automation.ack_failed')} ${message(err)}`.trim());
		} finally {
			acking = null;
		}
		if (done) await focusAfterAck(a.id);
	}

	/**
	 * The Acknowledge button is gone once the alert is acknowledged: the
	 * keyboard stays in the list, on the next alert's Acknowledge, else on
	 * the row's menu or its first button.
	 */
	async function focusAfterAck(id: string) {
		await tick();
		const rows = [...document.querySelectorAll<HTMLTableRowElement>('.alerts-table tbody tr[data-key]')];
		const at = rows.findIndex((r) => r.dataset.key === id);
		if (at < 0) return;
		const next = rows.slice(at + 1).find((r) => r.querySelector('.ack-btn'));
		const target =
			next?.querySelector<HTMLElement>('.ack-btn') ??
			rows[at]?.querySelector<HTMLElement>('td.actions button') ??
			rows[at]?.querySelector<HTMLElement>('button');
		target?.focus();
	}

	const openAlerts = $derived(alerts.filter((a) => !isAcknowledged(a)).length);
	const alertShare = $derived([
		{ value: openAlerts, label: t('automation.legend_open'), tone: 'warning' as const },
		{ value: alerts.length - openAlerts, label: t('automation.legend_acknowledged'), tone: 'ok' as const }
	]);
	const severityOptions = $derived([
		{ value: '', label: t('common.all') },
		{ value: 'info', label: t('automation.severity_info') },
		{ value: 'warning', label: t('automation.severity_warning') },
		{ value: 'critical', label: t('automation.severity_critical') }
	]);

	const alertColumns = $derived<Column<Alert>[]>([
		{
			id: 'time',
			label: t('automation.triggered_at'),
			cell: alertTimeCell,
			sortValue: (a) => a.triggered_at,
			class: 'col-time'
		},
		{ id: 'rule', label: t('automation.rule_name'), cell: alertRuleCell, sortValue: (a) => a.rule_name },
		{
			id: 'device',
			label: t('automation.device'),
			cell: alertDeviceCell,
			sortValue: (a) => a.device_name || a.device_id
		},
		{ id: 'details', label: t('automation.details'), cell: alertDetailsCell, class: 'col-details' },
		{
			id: 'severity',
			label: t('automation.severity'),
			cell: alertSeverityCell,
			sortValue: (a) => a.severity
		},
		{
			id: 'state',
			label: t('automation.status'),
			cell: alertStateCell,
			sortValue: (a) => (isAcknowledged(a) ? 1 : 0)
		},
		{ id: 'actions', label: t('common.actions'), labelHidden: true, cell: alertActionsCell, align: 'actions' }
	]);

	/* ── Commands ── */

	let commands = $state.raw<Command[]>([]);
	let commandsLoaded = $state(false);
	let commandsError = $state<string | null>(null);
	let sendOpen = $state(false);
	let openCommand = $state.raw<Command | null>(null);

	async function loadCommands() {
		try {
			commands = await listCommands();
			commandsError = null;
		} catch (err) {
			commandsError = `${t('automation.load_failed')} ${message(err)}`.trim();
		} finally {
			commandsLoaded = true;
		}
	}

	const waiting = $derived(commands.filter((c) => c.status === 'pending').length);
	const commandsCountText = $derived(
		`${t(pluralKey('automation.commands_count_one', 'automation.commands_count_many', commands.length))}, ${t('automation.waiting_count').replace('{count}', '{waiting}')}`
	);

	const commandColumns = $derived<Column<Command>[]>([
		{
			id: 'sent',
			label: t('automation.sent_at'),
			cell: sentCell,
			sortValue: (c) => c.created_at,
			class: 'col-time'
		},
		{
			id: 'device',
			label: t('automation.device'),
			cell: commandDeviceCell,
			primary: true,
			sortValue: (c) => c.device_id
		},
		{
			id: 'type',
			label: t('automation.command_type'),
			cell: commandTypeCell,
			sortValue: (c) => c.command_type
		},
		{ id: 'payload', label: t('automation.command_payload'), cell: payloadCell, class: 'col-payload' },
		{
			id: 'status',
			label: t('automation.command_status'),
			cell: commandStatusCell,
			sortValue: (c) => c.status
		},
		{
			id: 'actions',
			label: t('common.actions'),
			labelHidden: true,
			cell: commandActionsCell,
			align: 'actions'
		}
	]);

	/* ── Maintenance windows ── */

	let windows = $state.raw<MaintenanceWindow[]>([]);
	let serverZone = $state('');
	let windowsLoaded = $state(false);
	let windowsError = $state<string | null>(null);
	let windowSheet = $state<{ window: MaintenanceWindow | null } | null>(null);
	let windowMenuFor = $state<string | null>(null);
	let windowSeq = 0;

	async function loadWindows() {
		const mine = ++windowSeq;
		try {
			const out = await listWindows();
			if (mine !== windowSeq) return;
			windows = listed(out.windows);
			serverZone = out.serverZone;
			windowsError = null;
		} catch (err) {
			if (mine !== windowSeq) return;
			windowsError = refusalText(err, t, t('maintenance.load_failed'));
		} finally {
			if (mine === windowSeq) windowsLoaded = true;
		}
	}

	async function endNow(w: MaintenanceWindow) {
		const ok = await confirm({
			title: t('maintenance.end_confirm_title'),
			message: t('maintenance.end_confirm', { name: w.name, grace: lengthText(w.grace_minutes) }),
			confirmLabel: t('maintenance.end_now'),
			confirmIcon: ICONS.stop
		});
		if (!ok) return;
		try {
			await endWindow(w.id);
			toast.success(t('maintenance.ended_toast', { name: w.name }));
		} catch (err) {
			toast.error(refusalText(err, t, t('maintenance.action_failed')));
		}
		void loadWindows();
	}

	async function extend(w: MaintenanceWindow, minutes: number) {
		try {
			await extendWindow(w.id, minutes);
			toast.success(t('maintenance.extended_toast', { name: w.name, length: lengthText(minutes) }));
		} catch (err) {
			toast.error(refusalText(err, t, t('maintenance.action_failed')));
		}
		void loadWindows();
	}

	async function removeWindow(w: MaintenanceWindow) {
		const ok = await confirm({
			title: t('maintenance.delete'),
			message: t('maintenance.delete_confirm', { name: w.name }),
			confirmLabel: t('maintenance.delete_menu'),
			confirmIcon: ICONS.delete,
			danger: true
		});
		if (!ok) return;
		try {
			await deleteWindow(w.id);
			toast.success(t('maintenance.deleted_toast', { name: w.name }));
		} catch (err) {
			toast.error(refusalText(err, t, t('maintenance.action_failed')));
		}
		void loadWindows();
	}

	const windowColumns = $derived<Column<MaintenanceWindow>[]>([
		{
			id: 'name',
			label: t('maintenance.col_name'),
			cell: windowNameCell,
			primary: true,
			sortValue: (w) => w.name.toLowerCase(),
			class: 'col-name'
		},
		{
			id: 'devices',
			label: t('maintenance.col_devices'),
			cell: windowDevicesCell,
			sortValue: (w) => w.devices
		},
		{ id: 'run', label: t('maintenance.col_run'), cell: windowRunCell, sortValue: (w) => w.run_starts_at },
		{
			id: 'state',
			label: t('maintenance.col_state'),
			cell: windowStateCell,
			sortValue: (w) => ['running', 'grace', 'upcoming', 'over'].indexOf(w.state)
		},
		{
			id: 'held',
			label: t('maintenance.col_held'),
			cell: windowHeldCell,
			align: 'num',
			sortValue: (w) => w.held
		},
		{
			id: 'created_by',
			label: t('maintenance.col_created_by'),
			cell: windowCreatorCell,
			sortValue: (w) => w.created_by.toLowerCase()
		},
		{
			id: 'actions',
			label: t('common.actions'),
			labelHidden: true,
			cell: windowActionsCell,
			align: 'actions'
		}
	]);

	const tabs = $derived([
		{ id: 'rules', label: t('automation.rules') },
		{ id: 'alerts', label: t('automation.alerts') },
		...(canCommand ? [{ id: 'commands', label: t('automation.commands') }] : []),
		...(canMaintenance ? [{ id: 'maintenance', label: t('maintenance.tab') }] : []),
		{ id: 'responses', label: t('auto_response.tab') }
	]);
</script>

<!-- Rules -->
{#snippet ruleNameCell(r: AlertRule)}<span class="strong">{ruleNameText(r.name)}</span
	>{#if r.description}<span class="cell-sub">{ruleDescriptionText(r.description)}</span>{/if}{/snippet}
{#snippet conditionCell(r: AlertRule)}{labelFor(
		t,
		'type',
		r.condition_type
	)}{#if r.condition_type === DATE_FIELD_TYPE}<span class="cell-sub mono">{r.condition_field ?? ''}</span
		>{:else if r.condition_type !== 'custom'}<span class="cell-sub">{labelFor(t, 'op', r.condition_op)}</span
		>{/if}{#if !runsForApps(r)}<span class="cell-sub">{t('automation.idle_not_run_short')}</span
		>{/if}{/snippet}
{#snippet valueCell(r: AlertRule)}{#if r.condition_type === 'custom' || r.condition_value === null}<Empty
		/>{:else}{formatNumber(r.condition_value)}{/if}{/snippet}
{#snippet severityCell(r: AlertRule)}<Status
		tone={severityTone(r.severity)}
		label={labelFor(t, 'severity', r.severity)}
	/>{/snippet}
{#snippet scopeCell(r: AlertRule)}{#if r.scope_device_id}<ValueCopy value={r.scope_device_id} />{:else}{t(
			'automation.scope_all'
		)}{/if}{/snippet}
{#snippet recipientsCell(r: AlertRule)}{@const text = recipientsOf(r)}{#if text}{text}{:else}<Empty
		/>{/if}{/snippet}
{#snippet enabledCell(r: AlertRule)}{@const sz = snoozeStatus(
		r,
		t,
		snoozeTime
	)}{#if r.enabled && sz.paused}<Status tone="waiting" label={sz.paused} />{:else}<BooleanStatus
			value={r.enabled}
			on={t('automation.enabled')}
			off={t('automation.disabled')}
		/>{/if}{#if sz.muted}<span class="cell-sub">{sz.muted}</span>{/if}{#if r.quiet_hours}<span
			class="cell-sub">{quietSummary(r.quiet_hours, t)}</span
		>{/if}{/snippet}
{#snippet ruleActionsCell(r: AlertRule)}{#if canEdit}<Button
			size="sm"
			onclick={() => (ruleSheet = { rule: r })}>{t('actions.edit')}</Button
		><MenuButton
			kebab
			label={t('automation.rule_actions', { name: ruleNameText(r.name) })}
			bind:open={
				() => ruleMenuFor === r.id,
				(v) => (ruleMenuFor = v ? r.id : ruleMenuFor === r.id ? null : ruleMenuFor)
			}
		>
			{#if r.enabled}
				<MenuItem
					icon="pause"
					haspopup="dialog"
					onselect={() =>
						(snoozeAsk = { question: snoozeQuestion('pause', t, { rule: ruleNameText(r.name) }), rule: r })}
					>{t('maintenance.rule_pause_menu')}…</MenuItem
				>
				{#if r.pause_ends_at || r.paused_by}
					<MenuItem icon={ICONS.run} onselect={() => void resume(r)}
						>{t('maintenance.rule_resume_menu')}</MenuItem
					>
				{/if}
			{/if}
			<MenuItem icon={r.enabled ? ICONS.disable : ICONS.enable} onselect={() => void toggleRule(r)}
				>{r.enabled ? t('automation.disable_rule') : t('automation.enable_rule')}</MenuItem
			>
			<MenuDivider />
			<MenuItem icon={ICONS.delete} danger onselect={() => void removeRule(r)}
				>{t('automation.delete_rule_menu')}…</MenuItem
			>
		</MenuButton>{/if}{/snippet}

<!-- Alerts -->
{#snippet alertTimeCell(a: Alert)}<Time value={a.triggered_at} />{/snippet}
{#snippet alertRuleCell(a: Alert)}{@const name = alertRuleName(a)}{#if name}{name}{:else}<Empty
		/>{/if}{/snippet}
{#snippet alertDeviceCell(a: Alert)}{#if a.device_id && a.device_name}{a.device_name}<span class="cell-sub"
			><ValueCopy value={a.device_id} /></span
		>{:else if a.device_id}<ValueCopy value={a.device_id} />{:else}<Empty />{/if}{/snippet}
{#snippet alertDetailsCell(a: Alert)}{@const reading = readingText(
		a.reading,
		t
	)}{#if reading}{reading}{:else if a.message}{a.message}{:else if a.measured_value !== null}{formatNumber(
			a.measured_value
		)}{:else}<Empty />{/if}{/snippet}
{#snippet alertSeverityCell(a: Alert)}<Status
		tone={severityTone(a.severity)}
		label={labelFor(t, 'severity', a.severity)}
	/>{/snippet}
{#snippet alertStateCell(a: Alert)}{#if isAcknowledged(a)}<Status
			tone="good"
			label={a.acknowledged_by
				? t('automation.acknowledged_by', { name: a.acknowledged_by })
				: t('automation.acknowledged')}
		/>{:else}<Status tone="waiting" label={t('automation.unacknowledged')} />{/if}{#if a.held_by}<span
			class="cell-sub alert-mark"
			><Tag icon="build" label={t('maintenance.held_by', { name: a.held_by })} /></span
		>{:else if a.quiet}<span class="cell-sub alert-mark"
			><Tag icon="bedtime" label={t('maintenance.quiet_badge')} /></span
		>{/if}{/snippet}
{#snippet alertActionsCell(a: Alert)}{#if canEdit && !isAcknowledged(a)}<Button
			size="sm"
			class="ack-btn"
			icon={ICONS.accept}
			busy={acking === a.id}
			onclick={() => void ack(a)}>{t('automation.acknowledge')}</Button
		>{/if}{#if canEdit && a.rule_id && a.device_id}<MenuButton
			kebab
			label={t('maintenance.alert_actions', { name: alertRuleName(a) || a.rule_id })}
			bind:open={
				() => alertMenuFor === a.id,
				(v) => (alertMenuFor = v ? a.id : alertMenuFor === a.id ? null : alertMenuFor)
			}
		>
			<MenuItem icon="volume_off" haspopup="dialog" onselect={() => askMute(a)}
				>{t('maintenance.alert_mute_menu')}…</MenuItem
			>
		</MenuButton>{/if}{/snippet}

<!-- Commands -->
{#snippet sentCell(c: Command)}<Time value={c.created_at} />{#if c.created_by}<span class="cell-sub"
			>{t('automation.sent_by', { name: c.created_by })}</span
		>{/if}{/snippet}
{#snippet commandDeviceCell(c: Command)}<span class="mono">{c.device_id}</span>{/snippet}
{#snippet commandTypeCell(c: Command)}{labelFor(t, 'cmd_type', c.command_type)}{/snippet}
{#snippet payloadCell(c: Command)}<span class="mono" title={c.payload}>{truncate(c.payload)}</span>{/snippet}
{#snippet commandStatusCell(c: Command)}<Status
		tone={commandTone(c.status)}
		label={labelFor(t, 'status', c.status)}
	/>{/snippet}
{#snippet commandActionsCell(c: Command)}<Button size="sm" onclick={() => (openCommand = c)}
		>{c.has_result || c.result ? t('automation.view_result') : t('automation.details')}</Button
	>{/snippet}

<!-- Maintenance windows -->
{#snippet windowNameCell(w: MaintenanceWindow)}<span class="strong">{w.name}</span>{#if w.note}<span
			class="cell-sub">{w.note}</span
		>{/if}{#if w.source === 'devices' || w.source === 'fleet_task'}<span class="cell-sub"
			>{t(`maintenance.source_${w.source}`)}</span
		>{/if}{/snippet}
{#snippet windowDevicesCell(w: MaintenanceWindow)}{devicesText(w, t)}{#if w.devices >= 0}<span
			class="cell-sub mono"
			title={w.scope}>{scopeSummary(w.scope)}</span
		>{/if}{/snippet}
{#snippet windowRunCell(w: MaintenanceWindow)}{runText(w, t)}{#if scheduleText(w, t)}<span class="cell-sub"
			>{scheduleText(w, t)}</span
		>{/if}{/snippet}
{#snippet windowStateCell(w: MaintenanceWindow)}<Status
		tone={stateTone(w.state)}
		label={t(stateKey(w.state))}
	/>{/snippet}
{#snippet windowHeldCell(w: MaintenanceWindow)}{formatNumber(w.held)}{/snippet}
{#snippet windowCreatorCell(w: MaintenanceWindow)}{#if w.created_by}{w.created_by}{:else}<Empty
		/>{/if}{/snippet}
{#snippet windowActionsCell(w: MaintenanceWindow)}{#if canManageWindows && w.can_edit}<Button
			size="sm"
			onclick={() => (windowSheet = { window: w })}>{t('actions.edit')}</Button
		><MenuButton
			kebab
			label={t('maintenance.window_actions', { name: w.name })}
			bind:open={
				() => windowMenuFor === w.id,
				(v) => (windowMenuFor = v ? w.id : windowMenuFor === w.id ? null : windowMenuFor)
			}
		>
			{#if canEnd(w)}
				<MenuItem icon={ICONS.stop} onselect={() => void endNow(w)}>{t('maintenance.end_now')}…</MenuItem>
			{/if}
			{#if canExtend(w)}
				{#each EXTEND_MINUTES as m (m)}
					<MenuItem icon={ICONS.add} onselect={() => void extend(w, m)}
						>{t('maintenance.extend_by', { length: lengthText(m) })}</MenuItem
					>
				{/each}
			{/if}
			{#if canEnd(w) || canExtend(w)}<MenuDivider />{/if}
			<MenuItem icon={ICONS.delete} danger onselect={() => void removeWindow(w)}
				>{t('maintenance.delete_menu')}…</MenuItem
			>
		</MenuButton>{/if}{/snippet}

{#if !allowed}
	<NoAccess />
{:else}
	<div class="page page-wide automation-page">
		<div class="page-head">
			<h1>{t('nav.automation')}</h1>
			<p class="page-description">
				{wazuhImporting
					? `${t('automation.page_description')} ${t('automation.page_description_wazuh')}`
					: t('automation.page_description')}
			</p>
		</div>
		<ReadOnlyHint writes={['server.config']} />

		<Tabs {tabs} value={tab} label={t('nav.automation')} onchange={selectTab}>
			{#snippet children(id)}
				{#if id === 'rules'}
					<div class="panel">
						<div class="panel-head">
							<!-- When each kind of rule is checked is said in the rule's sheet, beside its condition -->
							<p class="note">
								{wazuhImporting
									? `${t('automation.rules_note')} ${t('automation.rules_note_wazuh')}`
									: t('automation.rules_note')}
							</p>
							{#if canEdit}
								<Button variant="primary" icon={ICONS.add} onclick={() => (ruleSheet = { rule: null })}
									>{t('automation.create_rule')}</Button
								>
							{/if}
						</div>
						{#if rulesLoaded && !rulesError && rules.length}
							<LongOffHint {rules} onopen={canEdit ? (r) => (ruleSheet = { rule: r }) : undefined} />
							<CountLine text={rulesCountText} values={{ count: rules.length, enabled: enabledRules }} />
						{/if}
						<Table
							rows={rules}
							columns={ruleColumns}
							key={(r) => r.id}
							label={t('automation.rules')}
							onrowclick={canEdit ? (r) => (ruleSheet = { rule: r }) : undefined}
							loading={!rulesLoaded}
							loadingText={t('automation.loading_rules')}
							error={rulesError}
							onretry={() => void loadRules()}
							emptyText={t('automation.no_rules_hint')}
						/>
						<DeviceMutes {snoozes} {canEdit} onchanged={() => void loadRules()} />
					</div>
				{:else if id === 'alerts'}
					<div class="panel">
						<p class="note">{t('automation.alerts_note')}</p>
						<div class="filters">
							<SegmentedFilter
								label={t('automation.severity')}
								options={severityOptions}
								value={severity}
								onchange={setSeverity}
							/>
							<Checkbox
								inline
								label={t('maintenance.show_held')}
								checked={showHeld}
								onchange={(e) => setShowHeld(e.currentTarget.checked)}
							/>
						</div>
						{#if alertsLoaded && !alertsError && alerts.length}
							<CountLine
								text={t(
									pluralKey('automation.alerts_count_one', 'automation.alerts_count_many', alerts.length)
								)}
								values={{ count: alerts.length }}
							/>
							<ShareBar parts={alertShare} label={t('automation.alerts')} />
						{/if}
						<Table
							class="alerts-table"
							rows={alerts}
							columns={alertColumns}
							key={(a) => a.id}
							label={t('automation.alerts')}
							loading={!alertsLoaded}
							loadingText={t('automation.loading_alerts')}
							error={alertsError}
							onretry={() => void loadAlerts()}
							emptyText={heldHidden
								? t('automation.no_alerts_held_hidden')
								: severity
									? t('automation.no_alerts_filtered')
									: t('automation.no_alerts_hint')}
						/>
					</div>
				{:else if id === 'responses'}
					<ResponsesTab {canEdit} />
				{:else if id === 'maintenance'}
					<div class="panel">
						<div class="panel-head">
							<p class="note">{t('maintenance.note')}</p>
							{#if canManageWindows}
								<Button variant="primary" icon={ICONS.add} onclick={() => (windowSheet = { window: null })}
									>{t('maintenance.new_window')}</Button
								>
							{/if}
						</div>
						{#if windowsLoaded && !windowsError && windows.length}
							<CountLine
								text={t(
									pluralKey('maintenance.windows_count_one', 'maintenance.windows_count_many', windows.length)
								)}
								values={{ count: windows.length }}
							/>
						{/if}
						<Table
							rows={windows}
							columns={windowColumns}
							key={(w) => w.id}
							label={t('maintenance.tab')}
							onrowclick={canManageWindows
								? (w) => {
										if (w.can_edit) windowSheet = { window: w };
									}
								: undefined}
							loading={!windowsLoaded}
							loadingText={t('maintenance.loading')}
							error={windowsError}
							onretry={() => void loadWindows()}
							emptyText={t('maintenance.empty')}
						/>
					</div>
				{:else}
					<div class="panel">
						<div class="panel-head">
							<div class="notes">
								<p class="note">{t('automation.commands_note')}</p>
								{#if !canReadCommands}<p class="note" id="commands-need-fleet">
										{t('automation.commands_need_fleet')}
									</p>{:else if canEdit && !canSendCommands}<p class="note" id="commands-need-fleet">
										{t('automation.commands_need_fleet_write')}
									</p>{/if}
							</div>
							{#if canEdit}
								<Button
									variant="primary"
									icon={ICONS.send}
									disabled={!canSendCommands}
									aria-describedby={canSendCommands ? undefined : 'commands-need-fleet'}
									onclick={() => (sendOpen = true)}>{t('automation.send_command')}</Button
								>
							{/if}
						</div>
						{#if canReadCommands}
							{#if commandsLoaded && !commandsError && commands.length}
								<CountLine text={commandsCountText} values={{ count: commands.length, waiting }} />
							{/if}
							<Table
								rows={commands}
								columns={commandColumns}
								key={(c) => c.id}
								label={t('automation.commands')}
								onrowclick={(c) => (openCommand = c)}
								loading={!commandsLoaded}
								loadingText={t('automation.loading_commands')}
								error={commandsError}
								onretry={() => void loadCommands()}
								emptyText={t('automation.no_commands_hint')}
							/>
						{/if}
					</div>
				{/if}
			{/snippet}
		</Tabs>
	</div>
{/if}

{#if ruleSheet}
	<RuleSheet
		rule={ruleSheet.rule}
		onclose={() => (ruleSheet = null)}
		onchanged={() => void loadRules()}
		onsaved={() => {
			ruleSheet = null;
			void loadRules();
		}}
	/>
{/if}

{#if snoozeAsk}
	<SnoozeDialog question={snoozeAsk.question} onanswer={answerSnooze} onclose={() => (snoozeAsk = null)} />
{/if}

{#if sendOpen && canSendCommands}
	<CommandDialog
		onclose={() => (sendOpen = false)}
		onsent={() => {
			sendOpen = false;
			void loadCommands();
		}}
	/>
{/if}

{#if openCommand}
	<CommandSheet command={openCommand} onclose={() => (openCommand = null)} />
{/if}

{#if windowSheet}
	<MaintenanceSheet
		window={windowSheet.window}
		{serverZone}
		onclose={() => (windowSheet = null)}
		onsaved={() => {
			windowSheet = null;
			void loadWindows();
		}}
	/>
{/if}

<style>
	.panel {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
		padding-top: 0;
	}
	/* The tab's note on the start side, its one action right after it */
	.panel-head {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-start;
		gap: var(--space-3) var(--space-4);
	}
	.panel-head > .note,
	.panel-head > .notes {
		flex: 0 1 var(--measure);
	}
	.notes {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
	}
	.note {
		max-width: var(--measure);
		margin: 0;
		color: var(--text-muted);
	}
	.strong {
		font-weight: var(--strong);
	}
	.filters {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2) var(--space-5);
	}
	.alert-mark {
		margin-top: var(--space-1);
	}
	.automation-page :global(.cell-sub) {
		display: block;
		color: var(--text-muted);
		font-size: var(--text-sm);
		font-weight: 400;
	}
	.automation-page :global(td.col-time) {
		white-space: nowrap;
	}
	/* A rule's or window's name and the text under it wrap in their column,
	   also one long word, so the other columns stay on the screen */
	.automation-page :global(tbody th.col-name) {
		min-width: 16ch;
		max-width: 48ch;
		overflow-wrap: anywhere;
	}
	.automation-page :global(td.col-details) {
		min-width: 20ch;
		max-width: 48ch;
		overflow-wrap: anywhere;
	}
	.automation-page :global(td.col-payload) {
		max-width: 32ch;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
</style>
