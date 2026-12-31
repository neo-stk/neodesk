<!--
  The device list (/devices). The list is the page: folders and groups
  beside it filter it, the toolbar above it searches and narrows it, and a
  click anywhere on a row opens the device panel. Access rules are folded
  under it.

  Data: GET /api/devices returns every device the user may see; search,
  filters and sorting run here on that list. One request per refresh: on
  load, every 60 s while the tab is visible (poll), after an action
  (deviceChanges), and on "Show deleted". Status changes arrive on
  /ws/device-status and are merged into the list in batches.

  Maintenance: GET /api/maintenance/devices with each load says which
  devices a maintenance window holds now; those rows get an icon whose
  tooltip names the window and until when. Start maintenance (selected
  devices, or a row's menu) opens a dialog for a window from now. A held
  row's menu offers End now and Extend when the answer allows them
  (can_end, can_extend), so accounts with Manage devices that can't open
  Automation can stop or lengthen a window they started.

  A list of more than 200 devices (LONG) draws only the rows on screen,
  each one line high, with fixed column widths. Its Tags column is narrow:
  the first tag and "+N" for the others, whose names the count's tooltip
  lists.

  URL: ?open=<id> opens the panel and follows the open device (lib/devices/url.ts);
  ?search= fills the search; ?status=online|offline|banned|mesh_agent picks the status filter.
  Device fields (lib/devices/fields.ts) stay in the address as they change: ?fc= the field
  columns shown, ?f=key:op:value (repeated) the field filters, ?sortBy=field.<key>&sortOrder=
  a sort by a field column. GET /api/device-fields says which fields the account sees; their
  values come with each device.
-->
<script lang="ts">
	import { rolloutStates, type RolloutState } from '#lib/api/wazuh.ts';
	import { createRawSnippet, tick, untrack } from 'svelte';
	import type { PageData } from './$types';
	import { page } from '$app/state';
	import { pushState, replaceState } from '$app/navigation';
	import {
		deleteDeviceGroup,
		deleteFolder,
		listDeviceGroups,
		getDevicesList,
		wazuhAgentPresets,
		type WazuhAgentPreset,
		listFolders,
		listTags,
		setDeviceGroups,
		type Device,
		type DeviceGroup,
		type Folder
	} from '#lib/api/devices.ts';
	import { ApiError } from '#lib/api/client.ts';
	import { heldDevices, type HeldDevices } from '#lib/api/maintenance.ts';
	import { listDeviceFields, type FieldDef } from '#lib/api/deviceFieldList.ts';
	import {
		fieldColumnId,
		fieldKeyOf,
		fieldSearchText,
		fieldSortValue,
		fieldValueText,
		filterByFields,
		knownFieldState,
		readFieldUrl,
		seenFields,
		writeFieldUrl,
		type FieldCondition
	} from '#lib/devices/fields.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { fieldChoiceLabel, fieldLabel, yesNoWords } from '#lib/devicefields/words.ts';
	import { link } from '#lib/nav.ts';
	import { heldFor, heldText } from '#lib/maintenance/model.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import * as act from '#lib/devices/actions.svelte.ts';
	import { deviceChanges, deviceMenu, devicesChanged } from '#lib/devices/actions.svelte.ts';
	import { preloadDialogs } from '#lib/devices/ask.svelte.ts';
	import { applyStatuses, parseLiveMessage } from '#lib/devices/live.ts';
	import {
		countDevices,
		deviceName,
		deviceState,
		filterDevices,
		isFiltered,
		isStatusFilter,
		lastSeenValue,
		PREF_SHOW_DELETED,
		searchText,
		stateLabelKey,
		responseMarks,
		stateTone,
		tagSummary,
		typeLabel,
		type Filters,
		type Scope,
		type StatusFilter
	} from '#lib/devices/model.ts';
	import { OPEN_PARAM, panelToUrl, urlToPanel, withOpen } from '#lib/devices/url.ts';
	import { closeDevice, devicePanel, openDevice, refreshDevice } from '#lib/state/devicePanel.svelte.ts';
	import { poll, socket } from '#lib/state/live.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Icon from '#lib/ui/Icon.svelte';
	import Tip from '#lib/ui/Tip.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import ColumnChooser from '#lib/ui/ColumnChooser.svelte';
	import CountLine from '#lib/ui/CountLine.svelte';
	import MenuButton from '#lib/ui/MenuButton.svelte';
	import MenuDivider from '#lib/ui/MenuDivider.svelte';
	import MenuItem from '#lib/ui/MenuItem.svelte';
	import OsIcon from '#lib/devices/OsIcon.svelte';
	import Platform from '#lib/devices/Platform.svelte';
	import SearchField from '#lib/ui/SearchField.svelte';
	import SegmentedFilter from '#lib/ui/SegmentedFilter.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Table from '#lib/ui/Table.svelte';
	import Tag from '#lib/ui/Tag.svelte';
	import TagSet from '#lib/ui/TagSet.svelte';
	import Time from '#lib/ui/Time.svelte';
	import ValueCopy from '#lib/ui/ValueCopy.svelte';
	import Empty from '#lib/ui/Empty.svelte';
	import ReadOnlyHint from '#lib/ui/ReadOnlyHint.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import type { Column, SortState } from '#lib/ui/table.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import AddComputerDialog from '#lib/onboard/AddComputerDialog.svelte';
	import { takeIntent } from '#lib/shell/intent.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import { lazy } from '#lib/util/lazy.ts';
	import { readJsonPref, readPref, writeJsonPref, writePref } from '#lib/util/storage.ts';
	import AccessRules from './AccessRules.svelte';
	import ScopeList, { type DropTarget } from './ScopeList.svelte';
	import TagFilter from './TagFilter.svelte';
	import FieldFilter from './FieldFilter.svelte';
	import LiveStatus from '#lib/ui/LiveStatus.svelte';
	import NewEntries from '#lib/ui/NewEntries.svelte';
	import { HeldPushes } from '#lib/state/held-pushes.svelte.ts';
	import { liveUpdates } from '#lib/state/live-updates.svelte.ts';

	/** Same storage keys as the old page, so switching back and forth keeps the choices */
	const PREF_COLUMNS = 'devices-visible-columns';
	/** Above this many rows the table renders only what is on screen, rows stay one line high */
	const LONG = 200;

	/* ── Data ── */

	let devices = $state.raw<Device[]>([]);
	let loaded = $state(false);
	let loadError = $state<string | null>(null);
	let folders = $state.raw<Folder[]>([]);
	/** The Add a computer dialog is open */
	let addComputer = $state(false);
	// Add a computer chosen in the search (Ctrl K)
	$effect(() => {
		if (takeIntent('add-computer') && can('enrollment.approve')) addComputer = true;
	});
	let groups = $state.raw<DeviceGroup[]>([]);
	let knownTags = $state.raw<string[]>([]);

	let showDeleted = $state(readPref(PREF_SHOW_DELETED) === '1');

	let inflight: AbortController | null = null;

	// The answers +page.ts asked for while the console started, each used once
	let { data }: { data: PageData } = $props();
	const early = untrack(() => new Map<string, Promise<unknown>>(Object.entries(data.early)));
	function first<T>(name: keyof PageData['early'], fresh: () => Promise<T>): Promise<T> {
		const p = early.get(name) as Promise<T | null> | undefined;
		early.delete(name);
		return p ? p.then((v) => v ?? fresh()) : fresh();
	}

	async function loadDevices(): Promise<void> {
		inflight?.abort();
		const ctrl = new AbortController();
		inflight = ctrl;
		const from = held.begin();
		try {
			const list = await first('devices', () => getDevicesList({ includeDeleted: showDeleted }, ctrl.signal));
			if (inflight !== ctrl) return;
			performance.mark('devices:data');
			devices = list.devices;
			wazuhPresetAvailable = !!list.wazuh_agent_presets;
			wazuhOutdatedAvailable = !!list.wazuh_outdated_preset;
			wazuhCriticalAvailable = !!list.wazuh_critical_preset;
			rolloutAvailable = !!list.wazuh_rollout;
			loadError = null;
			loaded = true;
			held.loaded(from);
		} catch (err) {
			if (err instanceof DOMException && err.name === 'AbortError') return;
			if (inflight !== ctrl) return;
			loaded = true;
			loadError = err instanceof Error && err.message ? err.message : t('errors.load_devices_failed');
			throw err;
		}
	}

	const quiet = (p: Promise<unknown>) => p.catch(() => undefined);

	/** The devices a maintenance window holds now; null until known or when the server has none */
	let maintenanceHeld = $state.raw<HeldDevices | null>(null);
	const loadHeld = () =>
		quiet(
			heldDevices().then(
				(h) => (maintenanceHeld = h),
				() => (maintenanceHeld = null)
			)
		);
	/** Pushes held while live updates are paused: the list stays as it is until shown */
	const held = new HeldPushes(loadDevices);
	let listEl = $state<HTMLElement | null>(null);
	const loadFolders = () =>
		first('folders', () => listFolders()).then(
			(f) => (folders = f),
			(err: unknown) => {
				if (err instanceof ApiError && err.status >= 500) toast.error(err.message);
			}
		);
	const loadGroups = () => quiet(first('groups', () => listDeviceGroups()).then((g) => (groups = g)));
	const loadTags = () => quiet(first('tags', () => listTags()).then((x) => (knownTags = x)));

	/* Device fields the account sees (their values come with the devices) */
	let fieldDefs = $state.raw<FieldDef[]>([]);
	let fieldsCanEdit = $state(false);
	let fieldsLoaded = $state(false);
	let fieldsError = $state<string | null>(null);
	const loadFields = () =>
		first('fields', () => listDeviceFields())
			.then((list) => {
				fieldDefs = seenFields(list.fields, list.sees_restricted);
				fieldsCanEdit = list.can_edit;
				fieldsLoaded = true;
				fieldsError = null;
			})
			// The fields loaded before stay, and with them the filters, columns and sort that use them
			.catch((err: unknown) => {
				fieldsError = err instanceof Error && err.message ? err.message : t('errors.server_error');
			});

	// The list: now, every 60 s while the tab is visible, once when it is shown again
	$effect(() => poll(loadDevices, { every: 60_000 }));
	// Which devices are in maintenance, as often
	$effect(() => poll(loadHeld, { every: 60_000 }));
	// What filters and menus need, in parallel with the list
	// The folder and group list is drawn once both have answered (or failed),
	// so the groups don't move down when the folders arrive
	let scopesReady = $state(false);
	$effect(() => {
		untrack(() => {
			void Promise.all([loadFolders(), loadGroups()]).then(() => (scopesReady = true));
			void loadTags();
			void loadFields();
		});
	});

	// After an action (here or in the panel): the list again
	let seenRevision = untrack(() => deviceChanges.revision);
	$effect(() => {
		const r = deviceChanges.revision;
		if (r === seenRevision) return;
		seenRevision = r;
		untrack(() => {
			void quiet(loadDevices());
			void loadTags();
			void loadHeld();
			void loadFields();
		});
	});

	// Status pushes, applied in batches of 250 ms
	$effect(() => {
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- a buffer, flushed into the list
		const pending = new Map<string, string>();
		let timer: ReturnType<typeof setTimeout> | null = null;
		const flush = () => {
			timer = null;
			const next = applyStatuses(devices, pending);
			pending.clear();
			if (next !== devices) devices = next as Device[];
		};
		const sock = socket('/ws/device-status', {
			onmessage: (data) => {
				const m = parseLiveMessage(data);
				if (!m) return;
				// Live updates paused: the list keeps what it shows until Refresh
				if (liveUpdates.paused) {
					if (m.kind === 'id-changed' && devicePanel.id === m.oldId) openDevice(m.newId);
					held.push();
					return;
				}
				if (m.kind === 'status') {
					pending.set(m.id, m.status);
					timer ??= setTimeout(flush, 250);
					if (devicePanel.id === m.id) refreshDevice(m.id);
				} else {
					// The open device got a new ID: follow it
					if (devicePanel.id === m.oldId) openDevice(m.newId);
					void quiet(loadDevices());
				}
			}
		});
		return () => {
			sock.close();
			if (timer) clearTimeout(timer);
		};
	});

	/* ── Filters ── */

	const urlParams = untrack(() => page.url.searchParams);
	let searchInput = $state(urlParams.get('search')?.trim() ?? '');
	let query = $state(untrack(() => searchInput));
	let status = $state<StatusFilter>(
		isStatusFilter(urlParams.get('status')) ? (urlParams.get('status') as StatusFilter) : 'all'
	);
	let scope = $state.raw<Scope>({ kind: 'all' });
	let tagFilter = $state.raw<string[]>([]);
	const urlFields = readFieldUrl(urlParams);
	/** Field columns shown (keys); the address wins over the stored choice */
	const PREF_FIELD_COLUMNS = 'devices-field-columns';
	let fieldColumns = $state<string[]>(
		urlFields.columns.length
			? urlFields.columns
			: readJsonPref<string[]>(PREF_FIELD_COLUMNS, []).filter((x) => typeof x === 'string')
	);
	let wazuhPresetAvailable = $state(false);
	/** Some device carries its state in a Wazuh agent rollout: the list filters by it */
	let rolloutAvailable = $state(false);
	const rolloutInURL = urlParams.get('wazuhRollout');
	let rolloutFilter = $state<RolloutState | ''>(rolloutStates.find((state) => state === rolloutInURL) ?? '');
	/** The one connection whose rollout the filter reads: a link from its page counts only that one */
	let rolloutConnection = $state(untrack(() => (rolloutFilter && urlParams.get('wazuhConnection')) || ''));
	const activeRollout = $derived(rolloutAvailable ? rolloutFilter : '');
	function filterRollout(state: RolloutState | '') {
		rolloutFilter = state;
		rolloutConnection = '';
	}
	let wazuhOutdatedAvailable = $state(false);
	let wazuhCriticalAvailable = $state(false);
	const presetAvailable = $derived<Record<WazuhAgentPreset, boolean>>({
		no_agent: wazuhPresetAvailable,
		disconnected: wazuhPresetAvailable,
		outdated: wazuhOutdatedAvailable,
		critical: wazuhCriticalAvailable
	});
	const availablePresets = $derived(wazuhAgentPresets.filter((preset) => presetAvailable[preset]));
	const presetLabel = (preset: WazuhAgentPreset) =>
		t(preset === 'critical' ? 'wazuh_state.field_critical' : `wazuh_agents.preset_${preset}`);
	const presetInURL = urlParams.get('wazuhAgent');
	let wazuhPreset = $state<WazuhAgentPreset | ''>(
		wazuhAgentPresets.find((preset) => preset === presetInURL) ?? ''
	);
	const activeWazuhPreset = $derived(
		wazuhPreset && availablePresets.includes(wazuhPreset) ? wazuhPreset : ''
	);
	let fieldConds = $state.raw<FieldCondition[]>(urlFields.conditions);
	let sort = $state<SortState | null>(urlFields.sort ?? { column: 'last_online', dir: 'desc' });

	// Once the fields are known, what the account doesn't see stops counting
	$effect(() => {
		if (!fieldsLoaded) return;
		const defs = fieldDefs;
		untrack(() => {
			const known = knownFieldState({ columns: fieldColumns, conditions: fieldConds, sort }, defs);
			if (known.columns.length !== fieldColumns.length) fieldColumns = known.columns;
			if (known.conditions.length !== fieldConds.length) fieldConds = known.conditions;
			if (known.sort !== sort) sort = known.sort ?? { column: 'last_online', dir: 'desc' };
		});
	});
	let selection = $state.raw(new Set<string>());

	// Typing stays instant; the list follows a moment later (sooner for short lists)
	$effect(() => {
		const v = searchInput.trim();
		if (v === untrack(() => query)) return;
		const wait = untrack(() => devices.length) > 1000 ? 150 : 50;
		const timer = setTimeout(() => (query = v), wait);
		return () => clearTimeout(timer);
	});

	// Search text per device, built once per loaded device (not per keystroke), with
	// the text of its text, long text and link fields
	const textOf = $derived.by(() => {
		const defs = fieldDefs;
		const textCache = new WeakMap<Device, string>();
		return (d: Device): string => {
			let s = textCache.get(d);
			if (s === undefined) {
				const extra = fieldSearchText(d, defs);
				s = extra ? `${searchText(d)} ${extra}` : searchText(d);
				textCache.set(d, s);
			}
			return s;
		};
	});

	const filters = $derived<Filters>({ query, status, scope, tags: tagFilter, showDeleted });
	const filtered = $derived(
		filterByFields(filterDevices(devices, filters, groups, textOf), fieldConds, fieldDefs).filter(
			(device) =>
				(!activeWazuhPreset || device.wazuh_agent_presets?.includes(activeWazuhPreset)) &&
				(!activeRollout ||
					(rolloutConnection
						? device.wazuh_rollout_states?.[rolloutConnection]
						: device.wazuh_rollout_state) === activeRollout)
		)
	);
	/** The field filters wait for the fields, so the list doesn't show everything first */
	const fieldsPending = $derived(fieldConds.length > 0 && !fieldsLoaded);
	const counts = $derived(countDevices(devices, folders, groups));
	const liveCount = $derived(devices.reduce((n, d) => n + (d.soft_deleted ? 0 : 1), 0));
	const long = $derived(filtered.length > LONG);

	function setShowDeleted(on: boolean) {
		showDeleted = on;
		writePref(PREF_SHOW_DELETED, on ? '1' : '0');
		void quiet(loadDevices());
	}

	// A folder or group that is gone (deleted elsewhere) stops filtering
	$effect(() => {
		const s = scope;
		if (s.kind === 'folder' && folders.length && !folders.some((f) => f.id === s.id)) scope = { kind: 'all' };
		if (s.kind === 'group' && groups.length && !groups.some((g) => g.guid === s.guid))
			scope = { kind: 'all' };
	});

	/* ── The open device in the URL ── */

	type PanelState = { devicesOpen?: string };
	// pushState and replaceState change the address bar and page.state but not
	// page.url, so ?open= is read from the address bar: again after every
	// navigation (page.url) and every history step of our own (page.state)
	const urlOpen = $derived.by(() => {
		void page.url;
		void page.state;
		return new URL(location.href).searchParams.get(OPEN_PARAM) || null;
	});
	let lastPanelId: string | null = null;

	// The URL changed (deep link, Back, Forward): open or close the panel
	$effect(() => {
		const open = urlOpen;
		untrack(() => {
			const step = urlToPanel(open, devicePanel.id);
			if (step?.do === 'open') openDevice(step.id);
			else if (step?.do === 'close') closeDevice();
			lastPanelId = devicePanel.id;
		});
	});

	// The open device changed: the URL follows (Back closes the panel)
	$effect(() => {
		const id = devicePanel.id;
		untrack(() => {
			if (id === lastPanelId) return;
			lastPanelId = id;
			const pushed = !!(page.state as PanelState).devicesOpen;
			const step = panelToUrl(urlOpen, id, pushed);
			if (!step) return;
			// This page's own URL with ?open= changed: resolve() is for route paths
			// The address bar, not page.url: it has the field parameters written since
			const next = withOpen(new URL(location.href), step.do === 'back' ? null : step.id);
			const state: PanelState =
				step.do !== 'back' && step.id && (step.do === 'push' || pushed) ? { devicesOpen: step.id } : {};
			/* eslint-disable svelte/no-navigation-without-resolve */
			if (step.do === 'push') pushState(next, state);
			else if (step.do === 'replace') replaceState(next, state);
			else history.back();
			/* eslint-enable svelte/no-navigation-without-resolve */
		});
	});

	// Field columns, filters and a field sort go into the address as they change
	$effect(() => {
		const next = writeFieldUrl(new URL(location.href), {
			columns: fieldColumns,
			conditions: fieldConds,
			sort
		});
		if (wazuhPreset) next.searchParams.set('wazuhAgent', wazuhPreset);
		else next.searchParams.delete('wazuhAgent');
		if (rolloutFilter) next.searchParams.set('wazuhRollout', rolloutFilter);
		else next.searchParams.delete('wazuhRollout');
		if (rolloutConnection) next.searchParams.set('wazuhConnection', rolloutConnection);
		else next.searchParams.delete('wazuhConnection');
		untrack(() => {
			if (next.href === location.href) return;
			/* eslint-disable-next-line svelte/no-navigation-without-resolve -- this page's own URL */
			replaceState(next, page.state);
		});
	});

	// Leaving the page closes the panel the page opened
	$effect(() => () => {
		if (devicePanel.id && untrack(() => urlOpen)) closeDevice();
	});

	/* ── Columns ── */

	let listWidth = $state(0);
	const tightTable = $derived(listWidth > 736 && listWidth <= 860);
	/** The columns that leave a narrow table unless someone chose them. A long
	    list has fixed column widths, so its name column needs the room earlier. */
	const dropped = $derived(
		listWidth <= 736
			? []
			: [
					...(listWidth <= (long ? 1010 : 860) ? ['device_type'] : []),
					...(long && listWidth <= 806 ? ['tags'] : [])
				]
	);

	function observeListWidth(node: HTMLElement) {
		listWidth = node.clientWidth;
		if (typeof ResizeObserver !== 'function') return;
		const observer = new ResizeObserver(([entry]) => {
			if (entry) listWidth = entry.contentRect.width;
		});
		observer.observe(node);
		return () => observer.disconnect();
	}

	let hiddenColumns = $state<string[]>(
		readJsonPref<string[]>(PREF_COLUMNS, []).filter((x) => typeof x === 'string')
	);

	/** Columns that start hidden: they show once someone picks them */
	const OPT_IN = ['site'];
	const PREF_SHOWN_COLUMNS = 'devices-shown-columns';
	let shownColumns = $state<string[]>(
		readJsonPref<string[]>(PREF_SHOWN_COLUMNS, []).filter((x) => typeof x === 'string')
	);

	function setColumn(id: string, visible: boolean) {
		const key = fieldKeyOf(id);
		if (key) {
			fieldColumns = visible
				? [...fieldColumns.filter((k) => k !== key), key]
				: fieldColumns.filter((k) => k !== key);
			writeJsonPref(PREF_FIELD_COLUMNS, fieldColumns);
			if (!visible && sort?.column === id) sort = { column: 'last_online', dir: 'desc' };
			return;
		}
		const optIn = OPT_IN.includes(id);
		if (optIn || id === 'device_type' || id === 'tags') {
			shownColumns = visible
				? [...shownColumns.filter((c) => c !== id), id]
				: shownColumns.filter((c) => c !== id);
			writeJsonPref(PREF_SHOWN_COLUMNS, shownColumns);
			if (optIn) return;
		}
		hiddenColumns = visible
			? hiddenColumns.filter((c) => c !== id)
			: [...hiddenColumns.filter((c) => c !== id), id];
		writeJsonPref(PREF_COLUMNS, hiddenColumns);
	}

	const shown = (id: string) => {
		if (OPT_IN.includes(id)) return shownColumns.includes(id);
		if (dropped.includes(id)) return shownColumns.includes(id);
		return !hiddenColumns.includes(id);
	};
	/** The server has sites: the device answers carry one (null for none) */
	const hasSites = $derived(devices.some((d) => d.site !== undefined));

	/** Platform shows the full text the client reports, not only the system and its main version */
	const PREF_OS_DETAILS = 'devices-os-details';
	let osDetails = $state(readPref(PREF_OS_DETAILS) === '1');
	const columnOptions = $derived(
		shown('platform')
			? [{ id: 'os-details', label: tf('devices.os_details', 'Full OS details'), checked: osDetails }]
			: []
	);

	function setColumnOption(id: string, on: boolean) {
		if (id !== 'os-details') return;
		osDetails = on;
		writePref(PREF_OS_DETAILS, on ? '1' : '0');
	}

	/* A field column's cell: the value as text (never markup), the dash of Empty for none */
	const yesNo = $derived(yesNoWords());
	const noneText = $derived(tf('common.none', 'None'));
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- a cache of cell snippets, not state
	const fieldCells = new Map<string, { def: FieldDef; cell: Column<Device>['cell'] }>();
	function fieldCell(def: FieldDef): Column<Device>['cell'] {
		const kept = fieldCells.get(def.key);
		if (kept && kept.def === def) return kept.cell;
		const cell = createRawSnippet((row: () => Device) => ({
			render: () => '<span class="field-cell"></span>',
			setup: (element) => {
				const node = element as HTMLElement;
				$effect(() => {
					const text = fieldChoiceLabel(def, fieldValueText(def, row().fields?.[def.key], yesNo));
					node.replaceChildren();
					if (text) {
						node.textContent = text;
						node.title = def.type === 'longtext' ? text : '';
						return;
					}
					const empty = document.createElement('span');
					empty.className = 'value-empty';
					const dash = document.createElement('span');
					dash.setAttribute('aria-hidden', 'true');
					dash.textContent = '–';
					const sr = document.createElement('span');
					sr.className = 'sr-only';
					sr.textContent = noneText;
					empty.append(dash, sr);
					node.append(empty);
					node.title = '';
				});
			}
		}));
		fieldCells.set(def.key, { def, cell });
		return cell;
	}

	const fieldColumnList = $derived<Column<Device>[]>(
		fieldDefs.map((def) => ({
			id: fieldColumnId(def.key),
			label: fieldLabel(def),
			cell: fieldCell(def),
			sortValue: (d: Device) => fieldSortValue(def, d.fields?.[def.key]),
			align: def.type === 'number' ? ('num' as const) : undefined,
			hideable: true,
			visible: fieldColumns.includes(def.key),
			class: `col-field col-field-${def.type}`
		}))
	);

	const columns = $derived<Column<Device>[]>([
		{ id: 'id', label: t('devices.id'), cell: idCell, sortValue: (d) => d.id, class: 'col-id' },
		{
			id: 'hostname',
			label: t('devices.hostname'),
			cell: nameCell,
			primary: true,
			sortValue: (d) => deviceName(d).toLowerCase(),
			class: 'col-name'
		},
		{
			id: 'device_type',
			label: t('devices.device_type'),
			cell: typeCell,
			sortValue: (d) => d.device_type,
			hideable: true,
			visible: shown('device_type'),
			class: 'col-type'
		},
		{
			id: 'platform',
			label: t('devices.platform'),
			cell: platformCell,
			sortValue: (d) => d.platform || d.os,
			hideable: true,
			visible: shown('platform'),
			class: 'col-platform'
		},
		{
			id: 'last_online',
			label: t('devices.last_seen'),
			cell: seenCell,
			sortValue: lastSeenValue,
			hideable: true,
			visible: shown('last_online'),
			class: 'col-seen'
		},
		{
			id: 'status',
			label: t('devices.status'),
			cell: statusCell,
			hideable: true,
			visible: shown('status'),
			class: 'col-status'
		},
		{
			id: 'tags',
			label: t('devices.tags'),
			cell: tagsCell,
			hideable: true,
			visible: shown('tags'),
			class: 'col-tags'
		},
		...(hasSites
			? [
					{
						id: 'site',
						label: t('sites.site'),
						cell: siteCell,
						sortValue: (d: Device) => d.site?.name.toLowerCase() ?? '',
						hideable: true,
						visible: shown('site'),
						class: 'col-site'
					}
				]
			: []),
		...fieldColumnList,
		{
			id: 'actions',
			label: t('devices.actions'),
			labelHidden: true,
			cell: actionsCell,
			align: 'actions',
			class: 'col-actions'
		}
	]);

	/* ── Rows ── */

	/** The row whose menu is open (also opened by a right-click on the row) */
	let rowMenuFor = $state<string | null>(null);
	/** Where the right-click was, so the menu opens there; null: below the row's menu button */
	let rowMenuAt = $state<{ x: number; y: number } | null>(null);

	function rowClass(d: Device) {
		return [
			d.banned && 'banned-row',
			d.soft_deleted && 'deleted-row',
			!d.tags?.length && 'no-tags',
			dragId === d.id && 'dragging'
		];
	}

	function onRowContextMenu(e: MouseEvent) {
		const el = e.target instanceof Element ? e.target : null;
		if (!el || el.closest('.copy-btn, .menu-anchor, [role="menu"]')) return;
		const tr = el.closest<HTMLElement>('tr[data-key]');
		if (!tr?.dataset.key) return;
		e.preventDefault();
		// The context-menu key can report no position: fall back to the menu button
		rowMenuAt = e.clientX || e.clientY ? { x: e.clientX, y: e.clientY } : null;
		rowMenuFor = tr.dataset.key;
	}

	function setRowMenu(id: string, open: boolean) {
		if (open) {
			rowMenuAt = null;
			rowMenuFor = id;
		} else if (rowMenuFor === id) rowMenuFor = null;
	}

	/* ── Selection and bulk actions ── */

	const canEdit = $derived(can('device.edit'));
	const canDelete = $derived(can('device.delete'));
	const canGuest = $derived(can('guest.create'));
	const canMaintenance = $derived(act.may.maintenance({ id: '' }));
	const selectable = $derived(
		canEdit || canDelete || canGuest || canMaintenance || (fieldsCanEdit && can('device.fields_edit'))
	);
	const selected = $derived(selection.size ? filtered.filter((d) => selection.has(d.id)) : []);
	const selectedLive = $derived(selected.filter((d) => !d.soft_deleted && !d.remote_target));

	function clearSelection() {
		selection = new Set();
	}

	async function bulk(run: (list: Device[]) => Promise<boolean>) {
		if (await run(selectedLive)) clearSelection();
	}

	/* ── Drag a row onto a folder or group ── */

	let dragId = $state<string | null>(null);
	const canDrag = $derived(
		canEdit && !(typeof matchMedia !== 'undefined' && matchMedia('(pointer: coarse)').matches)
	);
	let dragImage: HTMLElement | null = $state(null);
	let dragDevice = $state.raw<Device | null>(null);
	const BLANK = typeof Image !== 'undefined' ? new Image() : null;
	if (BLANK) BLANK.src = 'data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7';

	function rowFor(el: EventTarget | null): HTMLElement | null {
		return el instanceof Element ? el.closest<HTMLElement>('tbody tr[data-key]') : null;
	}

	// The row becomes draggable when the pointer comes onto it (not over its
	// controls): the browser decides at mousedown whether a drag can start
	function onPointerOver(e: PointerEvent) {
		if (!canDrag || e.pointerType === 'touch') return;
		const tr = rowFor(e.target);
		if (!tr) return;
		const d = devices.find((x) => x.id === tr.dataset.key);
		tr.draggable =
			!!d && !d.soft_deleted && !(e.target as Element).closest('button, a, input, label, [role="menu"]');
	}

	function onDragStart(e: DragEvent) {
		const tr = rowFor(e.target);
		const d = tr ? devices.find((x) => x.id === tr.dataset.key) : undefined;
		if (!tr || !d || !e.dataTransfer) return;
		dragId = d.id;
		dragDevice = d;
		e.dataTransfer.effectAllowed = 'move';
		e.dataTransfer.setData('text/plain', d.id);
		if (BLANK && typeof e.dataTransfer.setDragImage === 'function') e.dataTransfer.setDragImage(BLANK, 0, 0);
		moveDragImage(e.clientX, e.clientY);
	}

	function moveDragImage(x: number, y: number) {
		if (!dragImage || (x === 0 && y === 0)) return;
		const rtl = getComputedStyle(dragImage).direction === 'rtl';
		const left = rtl ? x - dragImage.offsetWidth - 12 : x + 12;
		dragImage.style.transform = `translate(${Math.round(left)}px, ${Math.round(y + 12)}px)`;
		dragImage.hidden = false;
	}

	function endDrag() {
		dragId = null;
		dragDevice = null;
		document
			.querySelectorAll<HTMLElement>('tbody tr[draggable="true"]')
			.forEach((tr) => (tr.draggable = false));
	}

	// While dragging: the preview follows the pointer, the page scrolls near its edges
	$effect(() => {
		if (!dragId) return;
		let y: number | null = null;
		let raf = 0;
		const over = (e: DragEvent) => {
			y = e.clientY;
			moveDragImage(e.clientX, e.clientY);
		};
		const tickScroll = () => {
			raf = requestAnimationFrame(tickScroll);
			if (y === null) return;
			const edge = 56;
			const speed = (depth: number) => 4 + Math.min(1, Math.max(0, depth / edge)) * 16;
			if (y < edge) window.scrollBy(0, -speed(edge - y));
			else if (y > window.innerHeight - edge) window.scrollBy(0, speed(y - (window.innerHeight - edge)));
		};
		document.addEventListener('dragover', over, true);
		raf = requestAnimationFrame(tickScroll);
		return () => {
			document.removeEventListener('dragover', over, true);
			cancelAnimationFrame(raf);
		};
	});

	async function onDrop(target: DropTarget, id: string) {
		endDrag();
		const d = devices.find((x) => x.id === id);
		if (!d) return;
		if (target.kind === 'folder') await act.moveToFolder([d], target.id);
		else if (target.kind === 'unassigned') await act.moveToFolder([d], null);
		else await dropOnGroup(d, target);
	}

	/** A device is in at most one manual group: dropping on one replaces it; "All groups" takes it out of the open one */
	async function dropOnGroup(d: Device, target: DropTarget) {
		const manual = (d.groups ?? [])
			.filter((g) => !['tag', 'field'].includes(g.source_type || 'manual'))
			.map((g) => g.guid ?? '');
		try {
			if (target.kind === 'all-groups') {
				if (scope.kind !== 'group') return;
				const open = scope.guid;
				if (!manual.includes(open)) return;
				await setDeviceGroups(
					d.id,
					manual.filter((g) => g !== open)
				);
				toast.success(t('devices.group_membership_removed'));
			} else if (target.kind === 'group') {
				if (manual.length === 1 && manual[0] === target.guid) return;
				await setDeviceGroups(d.id, [target.guid]);
				toast.success(t('devices.group_membership_added'));
			}
			devicesChanged(d.id);
			void loadGroups();
		} catch (err) {
			toast.error(err instanceof Error ? err.message : t('errors.server_error'));
		}
	}

	/* ── Page actions, folders, groups, tags ── */

	const folderDialogCode = lazy(() => import('./FolderDialog.svelte'));
	const groupSheetCode = lazy(() => import('./GroupSheet.svelte'));
	const billingSheetCode = lazy(() => import('./GroupBillingSheet.svelte'));
	const tagsSheetCode = lazy(() => import('./ManageTagsSheet.svelte'));
	const fieldBulkCode = lazy(() => import('./FieldBulkDialog.svelte'));
	/** Set field: the devices it sets the field on */
	let fieldBulkFor = $state.raw<string[] | null>(null);
	const canSetFields = $derived(fieldsCanEdit && can('device.fields_edit') && fieldDefs.length > 0);
	const fieldTransferCode = lazy(() => import('./FieldTransferSheet.svelte'));

	let folderDialog = $state<{ folder: Folder | null } | null>(null);
	let groupSheet = $state<{ group: DeviceGroup | null } | null>(null);
	let billingFor = $state.raw<DeviceGroup | null>(null);
	const passwordsSheetCode = lazy(() => import('#lib/devices/DevicePasswordsSheet.svelte'));
	let passwordsFor = $state.raw<{ type: 'folder' | 'group'; id: string; name: string } | null>(null);
	let manageTags = $state(false);
	let fieldTransfer = $state(false);

	async function removeFolder(f: Folder) {
		const ok = await confirm({
			title: t('folders.delete'),
			message: t('folders.delete_confirm'),
			confirmLabel: t('actions.delete'),
			confirmIcon: ICONS.delete,
			danger: true
		});
		if (!ok) return;
		try {
			await deleteFolder(f.id);
			toast.success(t('folders.delete_success'));
			if (scope.kind === 'folder' && scope.id === f.id) scope = { kind: 'all' };
			void loadFolders();
			devicesChanged();
		} catch (err) {
			toast.error(err instanceof Error ? err.message : t('errors.server_error'));
		}
	}

	async function removeGroup(g: DeviceGroup) {
		const ok = await confirm({
			title: t('devices.delete_group'),
			message: t('devices.delete_group_confirm').replace('{name}', g.name ?? ''),
			confirmLabel: t('actions.delete'),
			confirmIcon: ICONS.delete,
			danger: true
		});
		if (!ok) return;
		try {
			await deleteDeviceGroup(g.guid ?? '');
			toast.success(t('devices.group_deleted'));
			if (scope.kind === 'group' && scope.guid === g.guid) scope = { kind: 'all' };
			void loadGroups();
			devicesChanged();
		} catch (err) {
			toast.error(err instanceof Error ? err.message : t('errors.server_error'));
		}
	}

	/* ── Speed check: first rows on screen after the data arrived ── */

	$effect(() => {
		if (!loaded || !devices.length) return;
		// The row menu's dialogs, fetched while nobody needs them yet
		const idle = window.requestIdleCallback ?? ((fn: () => void) => setTimeout(fn, 200));
		idle(() => preloadDialogs());
		void tick().then(() =>
			requestAnimationFrame(() => {
				performance.mark('devices:rows');
				try {
					performance.measure('devices:render', 'devices:data', 'devices:rows');
				} catch {
					/* no data mark yet */
				}
			})
		);
	});

	const headlessOutdatedAvailable = $derived(devices.some((d) => d.headless_outdated));
	const statusOptions = $derived([
		{ value: 'all' as const, label: t('devices.filter_all') },
		{ value: 'online' as const, label: t('devices.filter_online') },
		{ value: 'offline' as const, label: t('devices.filter_offline') },
		{ value: 'mesh_agent' as const, label: t('mesh.filter_mesh') },
		{ value: 'banned' as const, label: t('devices.filter_banned') },
		{ value: 'isolated' as const, label: t('devices.filter_isolated') },
		// Only when a Headless install is behind the newest release: most
		// consoles have none, and the filter covers Headless alone.
		...(headlessOutdatedAvailable
			? [{ value: 'outdated' as const, label: t('devices.filter_outdated') }]
			: [])
	]);
</script>

{#snippet idCell(d: Device)}<ValueCopy value={d.id} />{/snippet}

{#snippet nameCell(d: Device)}<span class="device-name">{deviceName(d) || '–'}</span>{#if d.soft_deleted}<span
			class="row-note">{t('devices.deleted_badge')}</span
		>{:else}{@const h = heldFor(d.id, maintenanceHeld)}{#if h}<Tip
				text={heldText(h, t)}
				class="maintenance-mark"
				><Icon name="build" /><span class="sr-only">{t('maintenance.in_maintenance')}</span></Tip
			>{/if}{/if}{/snippet}

<!-- An empty server: where the first computers come from (Managed mode holds new ones under Join requests) -->
{#snippet firstSteps()}
	<Button size="sm" icon={ICONS.add} onclick={() => (addComputer = true)}>{t('onboard.invite.button')}</Button
	>
	<a href={link('/registrations')}>{t('devices.empty_join_requests')}</a>
{/snippet}

{#snippet typeCell(d: Device)}{#if d.device_type}<Tag label={typeLabel(d.device_type, t)} />{:else}<Empty
		/>{/if}{#if d.linked_peer_id}<span class="row-note" title={tf('mesh.linked_peer', 'Linked device')}
			><span aria-hidden="true">↔</span>
			<span class="sr-only">{tf('mesh.linked_peer', 'Linked device')}:</span>
			<span class="mono">{d.linked_peer_id}</span></span
		>{/if}{/snippet}

{#snippet platformCell(d: Device)}<Platform platform={d.platform || d.os} short={!osDetails} />{/snippet}

{#snippet seenCell(d: Device)}<Time value={d.last_online} empty={t('time.never')} wrapAtComma />{/snippet}

{#snippet statusCell(d: Device)}{@const s = deviceState(d)}<Status
		tone={stateTone(s)}
		label={t(stateLabelKey(s))}
		title={s === 'no_signal' ? t('devices.no_signal_tooltip') : undefined}
	/>{#each responseMarks(d) as m (m.key)}<span class="row-note"
			><Status tone={m.tone} label={t(m.key)} /></span
		>{/each}{/snippet}

{#snippet tagsCell(d: Device)}{#if long}{@const s = tagSummary(d.tags)}<span class="tags-cell tags-short"
			>{#if s}<Tag label={s.first} />{#if s.more.length}<Tag
						label="+{formatNumber(s.more.length)}"
						title={s.more.join(', ')}
					/>{/if}{:else}<Empty />{/if}</span
		>{:else}<span class="tags-cell"><TagSet tags={d.tags} /></span>{/if}{/snippet}
{#snippet siteCell(d: Device)}{#if d.site}{d.site.name}{:else}<Empty />{/if}{/snippet}

{#snippet actionsCell(d: Device)}<MenuButton
		kebab
		label="{t('devices.actions')}: {deviceName(d) || d.id}"
		at={rowMenuFor === d.id ? rowMenuAt : null}
		bind:open={() => rowMenuFor === d.id, (v) => setRowMenu(d.id, v)}
	>
		{#each deviceMenu(d, { knownTags, held: heldFor(d.id, maintenanceHeld) }) as group, gi (gi)}
			{#if gi > 0}<MenuDivider />{/if}
			{#each group as item (item.id)}
				<MenuItem class="act-{item.id}" icon={item.icon} danger={item.danger} onselect={() => void item.run()}
					>{item.label}</MenuItem
				>
			{/each}
		{/each}
	</MenuButton>{/snippet}

<div class="page page-wide devices-page">
	<div class="page-head">
		<h1>{t('devices.title')}</h1>
		<div class="page-meta" aria-live="polite">
			{#if loaded && !loadError}
				<CountLine text={t('devices.summary')} values={{ count: liveCount, online: counts.online }} />
			{/if}
		</div>
		<LiveStatus />
		<div class="page-actions">
			{#if can('enrollment.approve')}
				<Button
					class="add-computer-btn"
					variant="primary"
					icon={ICONS.add}
					onclick={() => (addComputer = true)}>{t('onboard.invite.button')}</Button
				>
			{/if}
			{#if can('remote_target.edit')}
				<Button class="add-target-btn" icon={ICONS.add} onclick={() => void act.addRemoteTarget()}
					>{t('devices.add_remote_target')}</Button
				>
			{/if}
		</div>
	</div>
	<ReadOnlyHint
		writes={[
			'device.edit',
			'device.delete',
			'device.ban',
			'device.change_id',
			'device.connection_mode',
			'guest.create',
			'remote_target.edit',
			'remote_target.delete',
			'billing.manage'
		]}
	/>

	<div class="devices-layout">
		<div class="devices-toolbar">
			<div class="toolbar-search">
				<SearchField label={t('devices.search_placeholder')} bind:value={searchInput} />
			</div>
			<div class="status-filter">
				<SegmentedFilter label={t('devices.status')} options={statusOptions} bind:value={status} />
			</div>
			<div class="toolbar-end">
				<Checkbox
					inline
					class="show-deleted"
					label={t('devices.show_deleted')}
					checked={showDeleted}
					onchange={(e) => setShowDeleted((e.currentTarget as HTMLInputElement).checked)}
				/>
				<TagFilter
					tags={knownTags}
					selected={tagFilter}
					onchange={(next) => (tagFilter = next)}
					onmanage={canEdit ? () => (manageTags = true) : undefined}
				/>
				{#if fieldDefs.length}
					<FieldFilter fields={fieldDefs} conditions={fieldConds} onchange={(next) => (fieldConds = next)} />
				{/if}
				{#if availablePresets.length}
					<MenuButton
						label={activeWazuhPreset
							? presetLabel(activeWazuhPreset)
							: t(wazuhCriticalAvailable ? 'wazuh_state.device_filter' : 'wazuh_agents.agent')}
						align="end"
					>
						{#if wazuhPreset}<MenuItem onselect={() => (wazuhPreset = '')}>{t('wazuh_agents.all')}</MenuItem
							>{/if}
						{#each availablePresets as preset (preset)}
							<MenuItem
								icon={wazuhPreset === preset ? 'check' : undefined}
								onselect={() => (wazuhPreset = preset)}>{presetLabel(preset)}</MenuItem
							>
						{/each}
					</MenuButton>
				{/if}
				{#if rolloutAvailable}
					<MenuButton
						label={activeRollout ? t(`wazuh_rollout.state_${activeRollout}`) : t('wazuh_rollout.filter')}
						align="end"
					>
						{#if rolloutFilter}<MenuItem onselect={() => filterRollout('')}>{t('wazuh_agents.all')}</MenuItem
							>{/if}
						{#each rolloutStates as state (state)}
							<MenuItem
								icon={rolloutFilter === state ? 'check' : undefined}
								onselect={() => filterRollout(state)}>{t(`wazuh_rollout.state_${state}`)}</MenuItem
							>
						{/each}
					</MenuButton>
				{/if}
				<ColumnChooser
					{columns}
					onchange={setColumn}
					options={columnOptions}
					onoption={setColumnOption}
					label={t('devices.columns')}
				/>
				<MenuButton kebab class="devices-more" label={t('customfields.toolbar_more')} align="end">
					<MenuItem class="act-field-transfer" icon={ICONS.download} onselect={() => (fieldTransfer = true)}
						>{t('customfields.transfer_menu')}</MenuItem
					>
				</MenuButton>
			</div>
		</div>

		<aside class="devices-filters">
			{#if scopesReady}<ScopeList
					{folders}
					{groups}
					{counts}
					{scope}
					canManage={canEdit}
					canBilling={can('billing.manage')}
					dragging={!!dragId}
					onscope={(s) => (scope = s)}
					onnewfolder={() => (folderDialog = { folder: null })}
					oneditfolder={(f) => (folderDialog = { folder: f })}
					ondeletefolder={removeFolder}
					onnewgroup={() => (groupSheet = { group: null })}
					oneditgroup={(g) => (groupSheet = { group: g })}
					ondeletegroup={removeGroup}
					onbilling={(g) => (billingFor = g)}
					canPasswords={can('device.password_set')}
					onpasswords={(target) => (passwordsFor = target)}
					ondrop={onDrop}
				/>{/if}
		</aside>

		<section class="devices-list" aria-label={t('devices.title')} {@attach observeListWidth}>
			{#if loaded && !loadError && wazuhPreset && !activeWazuhPreset}
				<p role="status">{t('wazuh_agents.preset_unavailable')}</p>
			{/if}
			{#if selected.length || (loaded && (isFiltered(filters) || fieldConds.length > 0 || activeWazuhPreset || activeRollout))}
				<div class="list-head" role="status">
					{#if selected.length}
						<CountLine
							text={tf('devices.selected_count', '{count} selected')}
							values={{ count: selected.length }}
						/>
						<div class="bulk">
							{#if canEdit}
								<Button
									class="bulk-tags"
									size="sm"
									icon={ICONS.tags}
									disabled={!selectedLive.length}
									onclick={() => bulk((l) => act.tagDevices(l, knownTags))}>{t('devices.tags')}</Button
								>
								<Button
									class="bulk-folder"
									size="sm"
									icon={ICONS.folder}
									disabled={!selectedLive.length}
									onclick={() => bulk(act.chooseFolder)}
									>{tf('devices.move_to_folder', 'Move to folder')}</Button
								>
							{/if}
							{#if canMaintenance}
								<Button
									class="bulk-maintenance"
									size="sm"
									icon="build"
									disabled={!selectedLive.length}
									onclick={() => bulk(act.startMaintenance)}>{t('maintenance.start_action')}</Button
								>
							{/if}
							{#if canSetFields}
								<Button
									class="bulk-field"
									size="sm"
									icon="edit_note"
									disabled={!selectedLive.length}
									onclick={() => (fieldBulkFor = selectedLive.map((d) => d.id))}
									>{t('customfields.bulk_set')}</Button
								>
							{/if}
							{#if canGuest}
								<Button
									class="bulk-guest"
									size="sm"
									icon={ICONS.guest_link}
									disabled={!selectedLive.length}
									onclick={() => bulk(act.createGuestLink)}>{t('guest_access.menu')}</Button
								>
							{/if}
							{#if canDelete}
								<Button
									class="bulk-delete"
									size="sm"
									variant="danger-quiet"
									icon={ICONS.delete}
									disabled={!selectedLive.length}
									onclick={() => bulk(act.deleteDevices)}>{t('actions.delete')}</Button
								>
							{/if}
							<Button class="bulk-clear" size="sm" variant="ghost" onclick={clearSelection}
								>{tf('devices.clear_selection', 'Clear selection')}</Button
							>
						</div>
					{:else}
						<CountLine
							text={tf('devices.showing_count', 'Showing {shown} of {total}')}
							values={{ shown: filtered.length, total: showDeleted ? devices.length : liveCount }}
						/>
					{/if}
				</div>
			{/if}

			<NewEntries {held} focus={() => listEl} />
			<!-- Mouse conveniences (drag, right-click); keyboard users have the row menu and the panel -->
			<!-- svelte-ignore a11y_no_static_element_interactions -->
			<div
				bind:this={listEl}
				class={['devices-table', long && 'is-long', shown('tags') && 'has-tags']}
				onpointerover={onPointerOver}
				ondragstart={onDragStart}
				ondragend={endDrag}
				oncontextmenu={onRowContextMenu}
			>
				<Table
					rows={filtered}
					{columns}
					key={(d) => d.id}
					label={t('devices.title')}
					bind:sort
					{selectable}
					bind:selection
					selectLabel={(d) => t('table.select_row', { name: deviceName(d) || d.id })}
					onrowclick={(d) => openDevice(d.id)}
					{rowClass}
					loading={!loaded || (fieldsPending && !fieldsError)}
					error={loadError && !devices.length ? loadError : fieldsPending ? fieldsError : null}
					onretry={() => {
						void quiet(loadDevices());
						if (!fieldsLoaded) void loadFields();
					}}
					emptyText={devices.length ? t('devices.empty_text') : t('devices.empty_none')}
					emptyActions={devices.length || !can('enrollment.approve') ? undefined : firstSteps}
					virtualThreshold={tightTable && osDetails ? Infinity : LONG}
					height={long ? 'max(24rem, calc(100dvh - var(--topbar-h, 56px) - 12rem))' : undefined}
				/>
			</div>
		</section>
	</div>

	<!-- Below the list: drawn once the list has its rows, so it doesn't jump down as they arrive -->
	{#if loaded}<AccessRules {groups} {devices} />{/if}
</div>

{#if dragDevice}
	<div class="drag-image" bind:this={dragImage} aria-hidden="true" hidden>
		<span class="drag-box">
			<OsIcon platform={dragDevice.platform || dragDevice.os} />
			<span class="drag-text">
				{#if deviceName(dragDevice)}<span class="drag-name">{deviceName(dragDevice)}</span>{/if}
				<span class="drag-id mono">{dragDevice.id}</span>
			</span>
		</span>
	</div>
{/if}

<!-- Dialogs and sheets that open on demand load then, so the list's first load stays small -->
{#if folderDialog}
	{#await folderDialogCode.open(() => (folderDialog = null)) then { default: FolderDialog }}
		<FolderDialog
			folder={folderDialog.folder}
			groupNames={groups.map((g) => g.name ?? '')}
			onclose={() => (folderDialog = null)}
			onsaved={() => {
				folderDialog = null;
				void loadFolders();
			}}
		/>
	{/await}
{/if}

{#if groupSheet}
	{#await groupSheetCode.open(() => (groupSheet = null)) then { default: GroupSheet }}
		<GroupSheet
			group={groupSheet.group}
			tags={knownTags}
			folderNames={folders.map((f) => f.name)}
			onclose={() => (groupSheet = null)}
			onsaved={() => {
				groupSheet = null;
				void loadGroups();
			}}
		/>
	{/await}
{/if}

{#if passwordsFor}
	{#await passwordsSheetCode.open(() => (passwordsFor = null)) then { default: DevicePasswordsSheet }}
		<DevicePasswordsSheet
			targetType={passwordsFor.type}
			targetId={passwordsFor.id}
			name={passwordsFor.name}
			onclose={() => (passwordsFor = null)}
		/>
	{/await}
{/if}
{#if billingFor}
	{#await billingSheetCode.open(() => (billingFor = null)) then { default: GroupBillingSheet }}
		<GroupBillingSheet group={billingFor} onclose={() => (billingFor = null)} />
	{/await}
{/if}

{#if manageTags}
	{#await tagsSheetCode.open(() => (manageTags = false)) then { default: ManageTagsSheet }}
		<ManageTagsSheet
			tags={knownTags}
			{devices}
			{groups}
			onclose={() => (manageTags = false)}
			onchanged={async (from, to) => {
				if (from && tagFilter.includes(from))
					tagFilter = to ? tagFilter.map((x) => (x === from ? to : x)) : tagFilter.filter((x) => x !== from);
				await Promise.all([loadTags(), loadGroups(), quiet(loadDevices())]);
			}}
		/>
	{/await}
{/if}

{#if fieldBulkFor}
	{#await fieldBulkCode.open(() => (fieldBulkFor = null)) then { default: FieldBulkDialog }}
		<FieldBulkDialog
			devices={fieldBulkFor}
			fields={fieldDefs}
			onclose={() => (fieldBulkFor = null)}
			onsaved={() => {
				fieldBulkFor = null;
				clearSelection();
				devicesChanged();
			}}
		/>
	{/await}
{/if}

{#if fieldTransfer}
	{#await fieldTransferCode.open(() => (fieldTransfer = false)) then { default: FieldTransferSheet }}
		<FieldTransferSheet onclose={() => (fieldTransfer = false)} />
	{/await}
{/if}

{#if addComputer}<AddComputerDialog {folders} onclose={() => (addComputer = false)} />{/if}

<style>
	/* The count sits right after the title; the page's buttons stay at the end */
	.devices-page .page-head h1 {
		margin-inline-end: 0;
	}
	.devices-page .page-head .page-meta {
		margin-inline-end: auto;
	}

	.devices-layout {
		display: grid;
		/* In rem, so the folder and group names grow with the browser's font size */
		grid-template-columns: 12.5rem minmax(0, 1fr);
		grid-template-areas:
			'. toolbar'
			'filters list';
		gap: 0 var(--space-6);
		align-items: start;
	}
	.devices-toolbar {
		grid-area: toolbar;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
		min-width: 0;
		margin-bottom: var(--space-2);
	}
	.toolbar-search {
		flex: 1 1 170px;
		min-width: 0;
		max-width: 280px;
	}
	.status-filter {
		min-width: 0;
		max-width: 100%;
	}
	/* Phones: the five status buttons stay on one line */
	@media (max-width: 480px) {
		.status-filter {
			--control-pad-x: var(--space-2);
		}
	}
	.toolbar-end {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-1) var(--space-2);
		margin-inline-start: auto;
	}
	/* Folders start on the table's header line: "Folders" lines up with the column headings */
	.devices-filters {
		grid-area: filters;
		position: sticky;
		top: calc(var(--topbar-h, 56px) + var(--space-4));
		max-height: calc(100vh - var(--topbar-h, 56px) - var(--space-6));
		overflow-y: auto;
		min-width: 0;
		/* The scroll box cuts what sticks out of it: room for the focus ring
		   (2px and 2px off) of the buttons on its edges, the layout unchanged */
		padding: var(--space-1);
		margin: calc(-1 * var(--space-1));
	}
	.devices-list {
		grid-area: list;
		min-width: 0;
		container: devlist / inline-size;
	}
	.list-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2) var(--space-4);
		min-height: var(--control-h-sm);
		margin-bottom: var(--space-2);
	}
	.bulk {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}

	/* ── Table cells ── */

	/* Wide: every column fits its content; tags take what is left, so the
	   row menu ends at the table's edge. Without tags the name takes the rest. */
	@container devlist (width > 736px) {
		.devices-table :global(:is(th, td).col-id),
		.devices-table :global(:is(th, td).col-type),
		.devices-table :global(:is(th, td).col-seen),
		.devices-table :global(:is(th, td).col-status),
		.devices-table :global(:is(th, td).col-actions) {
			width: 1%;
			white-space: nowrap;
		}
		.devices-table :global(:is(th, td).col-name) {
			white-space: nowrap;
		}
		/* A long name wraps inside its column (a long list keeps one line, cut
		   with "…"): the column is as wide as the name up to 280 px, less on a
		   narrow list so Platform keeps room for "Windows 10" on one line */
		.devices-table:not(.is-long) :global(tbody th.col-name .device-name) {
			display: inline-block;
			width: max-content;
			max-width: min(280px, 26cqi);
			white-space: normal;
			overflow-wrap: break-word;
		}
		.devices-table.has-tags :global(:is(th, td).col-name) {
			width: 1%;
		}
		.devices-table :global(tbody th.col-name) {
			max-width: 280px;
		}
		/* Platform has a fixed width: short names stay on one line, long ones
		   ("Linux 6.6 (Raspberry Pi)") wrap; an older date in Last seen wraps
		   after its comma only, so "23 hours ago" keeps one line (#678). A
		   long list keeps every row on one line instead. */
		.devices-table :global(:is(th, td).col-platform) {
			width: 10.5rem;
		}
		.devices-table:not(.is-long) :global(td.col-platform .platform),
		.devices-table:not(.is-long) :global(td.col-seen),
		.devices-table:not(.is-long) :global(td.col-seen .time) {
			white-space: normal;
		}
		.devices-table :global(td.col-tags) {
			min-width: 6.5rem;
			max-width: 0;
		}
	}
	.devices-table :global(td.col-seen),
	.devices-table :global(td.col-type) {
		color: var(--text-muted);
	}
	.device-name {
		font-weight: var(--strong);
	}
	.row-note {
		margin-inline-start: var(--space-2);
		color: var(--text-muted);
		font-size: var(--text-sm);
		font-weight: 400;
	}
	.devices-page :global(.maintenance-mark) {
		display: inline-flex;
		margin-inline-start: var(--space-2);
		vertical-align: middle;
		color: var(--warning);
	}
	.devices-page :global(.maintenance-mark .material-icons) {
		font-size: 18px;
	}
	.tags-cell {
		display: block;
		min-width: 0;
	}
	.tags-cell :global(.tag-set) {
		display: flex;
		flex-wrap: wrap;
	}
	.tags-cell :global(.tag) {
		min-width: 0;
	}
	.devices-table :global(tr.deleted-row > :is(td, th)) {
		color: var(--text-muted);
	}
	.devices-table :global(tr.dragging) {
		opacity: 0.5;
	}
	/* Field columns: one line each, a long text cut with "…" (the whole text in its tooltip) */
	.devices-table :global(td.col-field) {
		max-width: 16rem;
	}
	.devices-table :global(.field-cell) {
		display: block;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.devices-table :global(.field-cell .value-empty) {
		color: var(--text-muted);
	}

	/* A long list: every row one line high, so the table can render only the rows on screen.
	   Fixed column widths, so rows that scroll in and out don't make the browser
	   measure the whole table again. */
	/* An opaque scroll box lets the browser scroll it on the compositor
	   instead of painting the rows again on every step */
	.devices-table.is-long > :global(.table-scroll) {
		background: var(--bg);
	}
	@container devlist (width > 736px) {
		.devices-table.is-long :global(table) {
			table-layout: fixed;
		}
		.devices-table.is-long :global(th.select-col) {
			width: 2.75rem;
		}
		.devices-table.is-long :global(th.col-id) {
			width: 9.5rem;
		}
		/* The name takes what is left; Tags is narrow, one tag and a count */
		.devices-table.is-long :global(th.col-name) {
			width: auto;
		}
		.devices-table.is-long :global(th.col-type) {
			width: 7rem;
		}
		.devices-table.is-long :global(th.col-seen) {
			width: 8rem;
		}
		.devices-table.is-long :global(th.col-status) {
			width: 9.5rem;
		}
		.devices-table.is-long :global(td.col-status) {
			white-space: normal;
			line-height: 1.15;
		}
		.devices-table.is-long :global(td.col-status .row-note) {
			display: block;
			margin-inline-start: 0;
			font-size: var(--text-xs);
		}
		.devices-table.is-long :global(td.col-status .status) {
			white-space: normal;
		}
		.devices-table.is-long :global(th.col-tags) {
			width: 8.5rem;
		}
		/* The count's tooltip may leave the cell; the first tag is cut with "…" */
		.devices-table.is-long :global(td.col-tags) {
			overflow: visible;
		}
		.devices-table.is-long :global(th.col-actions) {
			width: 3.5rem;
		}
		.devices-table.is-long :global(:is(td, tbody th)) {
			overflow: hidden;
			text-overflow: ellipsis;
		}
	}
	/* A long list: every row one line high */
	.devices-table.is-long :global(:is(td, tbody th)) {
		white-space: nowrap;
	}
	.devices-table.is-long :global(td.col-platform .platform),
	.devices-table.is-long :global(tbody th.col-name .row-open) {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.tags-short {
		display: flex;
		gap: var(--space-1);
		align-items: center;
	}
	.tags-short > :global(.tag:first-child) {
		flex: 0 1 auto;
		min-width: 0;
	}
	.tags-short > :global(.tag + .tag) {
		flex: none;
	}

	@container devlist (736px < width <= 860px) {
		.devices-table {
			--row-pad-x: 0.375rem;
		}
		.devices-table:not(.is-long) :global(tbody th.col-name .device-name) {
			max-width: 15cqi;
		}
		.devices-table :global(:is(th, td).col-platform) {
			width: 7.5rem;
		}
		.devices-table:not(.is-long) :global(td.col-platform) {
			min-width: 7.5rem;
			max-width: 0;
		}
		.devices-table :global(td.col-platform .platform),
		.devices-table :global(td.col-platform .platform-name) {
			overflow: visible;
			white-space: normal;
			overflow-wrap: anywhere;
		}
		.devices-table.is-long :global(td.col-platform) {
			overflow: visible;
		}
		.devices-table :global(td.col-tags) {
			min-width: 4.25rem;
		}
		.devices-table:not(.is-long) :global(td.col-status) {
			white-space: normal;
		}
		.devices-table:not(.is-long) :global(tr:not(:has(.col-type)) > td.col-status) {
			min-width: 7.75rem;
		}
		.devices-table:not(.is-long) :global(td.col-status .row-note) {
			display: block;
			margin-inline-start: 0;
		}
		.devices-table:not(.is-long) :global(td.col-status .status) {
			white-space: normal;
		}
	}
	/* Keep room for the name and a tag with its count in a long list. */
	@container devlist (736px < width <= 1120px) {
		.devices-table.is-long :global(th.col-id) {
			width: 8.5rem;
		}
		.devices-table.is-long :global(th.col-platform) {
			width: 8.5rem;
		}
		.devices-table.is-long :global(th.col-tags) {
			width: 7rem;
		}
	}
	/* Without Type (see `dropped`) */
	@container devlist (736px < width <= 1010px) {
		.devices-table.is-long :global(th.select-col) {
			width: 2rem;
		}
		.devices-table.is-long :global(th.col-status) {
			width: 8.5rem;
		}
		.devices-table.is-long :global(th.col-actions) {
			width: 3.25rem;
		}
	}
	@container devlist (736px < width <= 860px) {
		.devices-table.is-long :global(th.col-id) {
			width: 7.25rem;
		}
		.devices-table.is-long :global(th.col-type) {
			width: 4.75rem;
		}
		.devices-table.is-long :global(th.col-platform) {
			width: 8.5rem;
		}
		.devices-table.is-long :global(th.col-seen) {
			width: 6.75rem;
		}
		.devices-table.is-long :global(th.col-tags) {
			width: 5.5rem;
		}
	}
	/* Narrow: each device is a short block instead of a wide row */
	@container devlist (width <= 736px) {
		.devices-table :global(thead) {
			position: absolute;
			width: 1px;
			height: 1px;
			overflow: hidden;
			clip-path: inset(50%);
		}
		/* Its controls (Select all, the sort buttons) still take focus:
		   the header shows as one wrapping line while one of them has it */
		.devices-table :global(thead:focus-within) {
			position: static;
			display: block;
			width: auto;
			height: auto;
			overflow: visible;
			clip-path: none;
		}
		.devices-table :global(thead:focus-within tr) {
			display: flex;
			flex-wrap: wrap;
			align-items: center;
			gap: 0 var(--space-2);
		}
		.devices-table :global(thead:focus-within th) {
			position: static;
			width: auto;
			border: 0;
		}
		.devices-table :global(table),
		.devices-table :global(tbody) {
			display: block;
		}
		.devices-table :global(tbody tr:not(.spacer, .state-row)) {
			display: grid;
			grid-template-columns: auto minmax(0, 1fr) minmax(0, max-content) auto;
			gap: 2px var(--space-3);
			padding: var(--space-3) var(--row-pad-x);
			border-bottom: 1px solid var(--rule);
		}
		.devices-table :global(tbody tr:not(.spacer, .state-row) > :is(td, th)) {
			display: block;
			width: auto;
			max-width: none;
			height: auto;
			padding: 0;
			border: 0;
			background: transparent;
			white-space: normal;
		}
		.devices-table :global(tbody tr > .select-col) {
			grid-column: 1;
			grid-row: 1 / span 3;
			align-self: center;
		}
		.devices-table :global(tbody tr > .col-name) {
			grid-column: 2;
			grid-row: 1;
		}
		.devices-table :global(tbody tr > .col-status) {
			grid-column: 3;
			grid-row: 1;
			text-align: end;
		}
		.devices-table :global(td.col-status .status) {
			white-space: normal;
		}
		.devices-table :global(tbody tr > .col-id) {
			grid-column: 2;
			grid-row: 2;
		}
		.devices-table :global(tbody tr > .col-seen) {
			grid-column: 3;
			grid-row: 2;
			text-align: end;
		}
		.devices-table :global(tbody tr > .col-platform) {
			grid-column: 2;
			grid-row: 3;
			color: var(--text-muted);
		}
		.devices-table :global(tbody tr > .col-type) {
			grid-column: 3;
			grid-row: 3;
			text-align: end;
		}
		.devices-table :global(tbody tr > .col-actions) {
			grid-column: 4;
			grid-row: 1 / span 3;
			align-self: center;
		}
		/* Keep a fourth line in a long list so tagged and untagged rows have the same slots. */
		.devices-table :global(tbody tr:not(.spacer, .state-row) > .col-tags) {
			grid-column: 2 / span 2;
			grid-row: 4;
		}
		.devices-table:not(.is-long) :global(tbody tr.no-tags > .col-tags) {
			display: none;
		}
		.devices-table :global(tbody tr:not(.spacer, .state-row):hover > :is(td, th)) {
			background: transparent;
		}
		.devices-table :global(tbody tr.spacer),
		.devices-table :global(tbody tr.state-row) {
			display: block;
		}
	}

	/* Drag preview: OS mark, name and ID next to the pointer */
	.drag-image {
		position: fixed;
		top: 0;
		left: 0;
		z-index: var(--layer-menu);
		pointer-events: none;
	}
	.drag-image[hidden] {
		display: none;
	}
	.drag-box {
		display: flex;
		align-items: center;
		gap: var(--space-2);
		max-width: 280px;
		padding: var(--space-2) var(--space-3);
		border: 1px solid var(--float-line);
		border-radius: var(--float-radius);
		background: var(--bg-float);
		color: var(--text);
		font-size: var(--text-sm);
		line-height: 1.35;
	}
	.drag-text {
		display: flex;
		flex-direction: column;
		min-width: 0;
	}
	.drag-name {
		overflow: hidden;
		font-weight: var(--strong);
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.drag-id {
		color: var(--text-muted);
		font-size: var(--text-xs);
	}

	/* ── Narrow screens ── */

	@container page (width <= 1040px) {
		.devices-layout {
			grid-template-columns: minmax(9.5rem, 17%) minmax(0, 1fr);
			grid-template-areas:
				'toolbar toolbar'
				'filters list';
			column-gap: var(--space-4);
		}
		.toolbar-search {
			flex: 1 1 150px;
			max-width: 240px;
		}
		.toolbar-end {
			margin-inline-start: 0;
		}
		.devices-filters :global(.filter-add) {
			--control-pad-x-sm: var(--space-1);
		}
	}

	@media (max-width: 899px) {
		.devices-layout {
			grid-template-columns: minmax(0, 1fr);
			grid-template-areas:
				'filters'
				'toolbar'
				'list';
			gap: var(--space-4);
		}
		.devices-toolbar {
			margin-bottom: 0;
		}
		.devices-filters {
			position: static;
			max-height: none;
			overflow: visible;
		}
		.toolbar-search {
			flex-basis: 100%;
			max-width: none;
		}
		.toolbar-end {
			margin-inline-start: 0;
		}
	}
	@media (max-width: 640px) {
		.page-actions {
			width: 100%;
		}
		.page-actions > :global(.btn) {
			flex: 1;
		}
	}
	/* Touch: the device name gets a 44px hit area; so does a row's checkbox,
	   through its cell (a tap anywhere in the cell ticks it) */
	@media (pointer: coarse) {
		.devices-table :global(:is(td, th).select-col) {
			min-width: 44px;
			min-height: 44px;
		}
		.devices-table :global(.row-open) {
			display: inline-flex;
			align-items: center;
			min-height: 44px;
		}
	}
</style>
