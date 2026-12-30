<!--
  Overview: the edit form in edit mode (passed in as children), the ban
  notice, current load, identity, the RDP/VNC target's connection, the
  connection mode, a Companion's unattended access, network and times.
  Everything from the device is text.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import type { Folder } from '#lib/api/devices.ts';
	import { TASK_TYPES } from '#lib/api/fleet.ts';
	import { formatBitRate, formatDateTime } from '#lib/i18n/format.ts';
	import { i18n, t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { resourceTypeKey } from '#lib/canvas/fleet.ts';
	import { docsHref } from '#lib/docs.ts';
	import { placementKey, viaNodeLabel } from '#lib/serverarea/sites.ts';
	import { can, canWrite } from '#lib/state/session.svelte.ts';
	import { platformId } from '#lib/devices/platform.ts';
	import BooleanStatus from '#lib/ui/BooleanStatus.svelte';
	import Button from '#lib/ui/Button.svelte';
	import Empty from '#lib/ui/Empty.svelte';
	import Facts, { type Fact } from '#lib/ui/Facts.svelte';
	import Meter from '#lib/ui/Meter.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Platform from '#lib/devices/Platform.svelte';
	import Status from '#lib/ui/Status.svelte';
	import TagSet from '#lib/ui/TagSet.svelte';
	import Time from '#lib/ui/Time.svelte';
	import User from '#lib/ui/User.svelte';
	import ValueCopy from '#lib/ui/ValueCopy.svelte';
	import Version from '#lib/ui/Version.svelte';
	import KeyRequestLines from '../KeyRequestLines.svelte';
	import { approveNewKey } from '../actions.svelte.ts';
	import { typeLabel } from '../model.ts';
	import {
		banLine,
		connectionModeOf,
		fleetRestrictionOf,
		reportsStalled,
		identityOf,
		liveLoad,
		USAGE_SOURCE_TEXT,
		usageSource,
		type PanelDevice
	} from '../panel-logic.ts';
	import { isCompanionDevice, isDesktopDevice } from '../unattended.ts';
	import ConnectionMode from './ConnectionMode.svelte';
	import PanelSection from './PanelSection.svelte';
	import ServiceKey from './ServiceKey.svelte';
	import SitePinDialog from './SitePinDialog.svelte';
	import UnattendedAccess from './UnattendedAccess.svelte';

	interface Props {
		device: PanelDevice;
		folders: Folder[] | null;
		editing: boolean;
		/** The edit form, in edit mode */
		children?: Snippet;
	}

	let { device, folders, editing, children }: Props = $props();

	/** A technical name, the same in every language */
	const UUID = 'UUID';
	const raw = $derived(device as Record<string, unknown>);
	const text = (v: unknown) => (typeof v === 'string' ? v : typeof v === 'number' ? String(v) : '');
	const identity = $derived(identityOf(device));
	const load = $derived(liveLoad(device));
	const stalled = $derived(reportsStalled(device));
	const conn = $derived(connectionModeOf(device, can));
	const ban = $derived(banLine(device));
	const sysVersion = $derived(text((device.sysinfo as Record<string, unknown> | null | undefined)?.version));
	const uuid = $derived(text(raw.uuid));
	const capabilities = $derived(
		Array.isArray(identity.capabilities) ? identity.capabilities.map(text).filter(Boolean).join(', ') : ''
	);
	const fleetTasks = $derived.by(() => {
		// Unattended access below says it, with what helps
		if (identity.waits_for_administrator === true) return '';
		const restriction = fleetRestrictionOf(device);
		if (restriction) return restriction;
		if (identity.fleet_admin === false) return t('fleet.task_type_script');
		if (identity.fleet_admin !== true) return '';
		return TASK_TYPES.filter((type) => type !== 'registry' || platformId(device.platform) === 'windows')
			.map((type) => t(`fleet.task_type_${type}`))
			.join(', ');
	});
	const resourceType = (type: string) => {
		const key = resourceTypeKey(type);
		return key ? t(key) : type;
	};
	const tier = $derived(String(device.status_tier ?? '').toLowerCase());
	const folderName = $derived.by(() => {
		if (!device.folder_id) return t('folders.unassigned');
		const f = folders?.find((x) => Number(x.id) === Number(device.folder_id));
		return f ? f.name : `#${device.folder_id}`;
	});
	const groupNames = $derived((device.groups ?? []).map((g) => g.name || g.guid));

	const credentialLabel: Record<string, string> = {
		saved: 'devices.remote_save_password',
		prompt: 'devices.remote_prompt_password',
		none: 'devices.remote_no_password'
	};
	const tlsLabel: Record<string, string> = {
		required: 'devices.remote_tls_required',
		preferred: 'devices.remote_tls_preferred',
		disabled: 'devices.remote_tls_disabled'
	};
	const keyed = (map: Record<string, string>, v: unknown) => {
		const k = map[text(v)];
		return k ? t(k) : text(v);
	};

	const source = $derived(usageSource(device));
	/** A network rate in bits per second */
	const rate = (v: number | null) => (v === null ? '–' : formatBitRate(v));
	const loadFacts = $derived<Fact[]>(
		load
			? [
					{ label: t('device_detail.metric_cpu'), value: cpuMeter },
					{ label: t('device_detail.metric_memory'), value: memoryMeter },
					{ label: t('device_detail.metric_disk'), value: diskMeter },
					...(load.netRx !== null || load.netTx !== null
						? [
								{
									label: t('device_detail.metric_network'),
									value: t('device_detail.network_rates', {
										received: rate(load.netRx),
										sent: rate(load.netTx)
									})
								}
							]
						: [])
				]
			: []
	);

	const identityFacts = $derived<Fact[]>([
		{ label: t('devices.id'), value: idValue },
		...(editing ? [] : [{ label: t('devices.display_name'), value: device.display_name }]),
		{ label: t('devices.hostname'), value: device.hostname || device.note },
		{ label: t('devices.username'), value: userValue },
		...(uuid ? [{ label: UUID, value: uuidValue }] : []),
		{ label: t('devices.platform'), value: platformValue },
		{ label: t('devices.device_type'), value: typeLabel(device.device_type, t) },
		...(sysVersion ? [{ label: t('device_detail.version'), value: versionValue }] : []),
		...(identity.product_sku ? [{ label: 'SKU', value: text(identity.product_sku) }] : []),
		...(identity.conn_mode
			? [{ label: t('device_detail.client_mode'), value: text(identity.conn_mode) }]
			: []),
		...(capabilities ? [{ label: t('device_detail.capabilities'), value: capabilities }] : []),
		...(fleetTasks ? [{ label: t('nav.fleet'), value: fleetTasks }] : [])
	]);

	const targetFacts = $derived<Fact[]>([
		{
			label: t('devices.remote_protocol'),
			value: text(device.remote_protocol || device.device_type).toUpperCase()
		},
		{ label: t('devices.remote_host'), value: addressValue },
		{ label: t('devices.remote_credentials'), value: keyed(credentialLabel, device.credential_mode) },
		{ label: t('devices.remote_tls'), value: keyed(tlsLabel, device.tls_mode) },
		{ label: t('devices.remote_enabled'), value: enabledValue }
	]);

	/* The site, on a server that has sites (the answer then has the member) */
	const hasSite = $derived(device.site !== undefined);
	const siteSource = $derived(placementKey(device.site_source));
	/* The relay node it comes through, at a site without internet access */
	const viaNode = $derived(viaNodeLabel(device.via_node));
	let pinning = $state(false);

	const networkFacts = $derived<Fact[]>([
		{ label: t('devices.ip_address'), value: ipValue },
		{ label: t('device_detail.folder'), value: folderName },
		...(hasSite ? [{ label: t('sites.site'), value: siteValue }] : []),
		...(viaNode ? [{ label: t('sites.via_node'), value: viaNodeValue }] : []),
		...(groupNames.length ? [{ label: t('device_detail.device_groups'), value: groupsValue }] : [])
	]);

	const timeFacts = $derived<Fact[]>([
		{ label: t('devices.first_seen'), value: firstSeenValue },
		{ label: t('devices.last_seen'), value: lastSeenValue },
		...(tier && tier !== 'online' && tier !== 'offline'
			? [{ label: t('device_detail.status_tier'), value: tierValue }]
			: [])
	]);
</script>

{#snippet cpuMeter()}<span class="dp-meter"><Meter value={load?.cpu} high={70} full={90} /></span>{/snippet}
{#snippet memoryMeter()}<span class="dp-meter"><Meter value={load?.memory} high={70} full={90} /></span
	>{/snippet}
{#snippet diskMeter()}<span class="dp-meter"><Meter value={load?.disk} high={70} full={90} /></span>{/snippet}
{#snippet idValue()}<ValueCopy value={device.id} label={t('devices.id')} />{/snippet}
{#snippet uuidValue()}<ValueCopy value={uuid} label={UUID} />{/snippet}
{#snippet userValue()}<User user={device.username} />{/snippet}
{#snippet platformValue()}<Platform platform={device.platform || device.os} />{/snippet}
{#snippet versionValue()}<Version version={sysVersion} />{/snippet}
{#snippet addressValue()}<ValueCopy
		value={device.host ? `${device.host}${device.port ? `:${device.port}` : ''}` : ''}
		label={t('devices.remote_host')}
	/>{/snippet}
{#snippet enabledValue()}<BooleanStatus value={device.enabled !== false} />{/snippet}
{#snippet ipValue()}<ValueCopy value={device.ip} label={t('devices.ip_address')} />{/snippet}
{#snippet groupsValue()}<TagSet tags={groupNames} />{/snippet}
{#snippet siteValue()}
	<span class="dp-site">
		<span>{device.site?.name || t('sites.no_site')}</span>
		{#if siteSource}<span class="dp-muted">({t(siteSource)})</span>{/if}
		{#if canWrite('device.edit') && !device.soft_deleted}
			<Button size="sm" onclick={() => (pinning = true)}>{t('sites.pin_change')}…</Button>
		{/if}
	</span>
{/snippet}
{#snippet viaNodeValue()}
	{#if viaNode}
		<span class="dp-via">
			<span>{t(viaNode.key, viaNode.params)}</span>
			<span class="dp-muted">{t('sites.via_node_note')}</span>
		</span>
	{/if}
{/snippet}
{#snippet firstSeenValue()}<Time value={device.created_at} relative={false} />{/snippet}
{#snippet lastSeenValue()}
	{#if device.last_online && formatDateTime(device.last_online, { empty: '' })}
		<Time value={device.last_online} relative={false} />
		<span class="dp-muted">(<Time value={device.last_online} />)</span>
	{:else}
		<Empty word={t('time.never')} />
	{/if}
{/snippet}
{#snippet tierValue()}<Status
		tone={tier}
		label={tier === 'degraded' || tier === 'critical' ? t(`device_detail.availability_status_${tier}`) : tier}
	/>{/snippet}

{@render children?.()}

{#if pinning}
	<SitePinDialog
		deviceId={device.id}
		deviceName={device.display_name || device.hostname || device.id}
		pinned={device.site_pin?.id ?? ''}
		orgs={device.site_orgs}
		onclose={() => (pinning = false)}
	/>
{/if}

{#if device.banned}
	<Notice tone="danger" title={t('device_detail.device_banned')} role="note">
		<p>{t(ban.key, { date: ban.at ? formatDateTime(ban.at) : '', user: ban.user })}</p>
		<p>
			{device.ban_reason
				? t('device_detail.ban_reason_line', { reason: device.ban_reason })
				: t('device_detail.no_reason')}
		</p>
	</Notice>
{/if}

{#if device.key_request}
	{@const req = device.key_request}
	<Notice tone="warning" title={tf('device_detail.key_request_title', 'New key')} role="note">
		<KeyRequestLines id={device.id} request={req} />
		<p>{tf('device_detail.key_request_what', 'Delete the device or approve the new key.')}</p>
		{#if can('enrollment.approve')}
			<Button size="sm" onclick={() => void approveNewKey(device, req)}
				>{tf('device_detail.approve_key', 'Approve new key')}</Button
			>
		{/if}
	</Notice>
{:else if device.key_refused}
	<Notice tone="warning" title={tf('device_detail.key_request_title', 'New key')} role="note">
		<p>
			{tf(
				'device_detail.key_refused_line',
				'This computer came back with a new key, so the server does not accept it and no session reaches it. A reinstall or a reset makes a new key. Send it an invite and approve the new key here, or delete the device.'
			)}
		</p>
	</Notice>
{/if}

{#if stalled}
	<Notice
		tone="warning"
		title={tf('device_detail.stalled_title', 'No reports since {when}', {
			when: formatDateTime(stalled.since)
		})}
		role="note"
	>
		<p>
			{#if stalled.reason === 'rejected'}
				{tf(
					'device_detail.stalled_rejected',
					"The computer is online, but the server can't open its reports. That happens when it was set back to an older state, such as from an image. Delete the device here and let it join again."
				)}
			{:else if stalled.reason === 'unsealed'}
				{tf(
					'device_detail.stalled_unsealed',
					"The computer is online, but the app on it couldn't get this server's key, so it only says that it is on. Check that a proxy in front of the server lets /api/telemetry/key through, then restart NeoDesk on the computer."
				)}
			{:else}
				{tf(
					'device_detail.stalled_missing',
					"The computer is online, but no report arrives. It reaches the ID server and not the server's API. Check the API server in its settings, and that no firewall blocks that address."
				)}
			{/if}
		</p>
	</Notice>
{/if}

{#if device.app_missing && !device.soft_deleted}
	<Notice tone="warning" title={t('device_detail.app_missing_title')} role="note">
		<p>{t('device_detail.app_missing_line')}</p>
		{#if device.app_missing_since}
			<p>{t('device_detail.app_missing_since', { date: formatDateTime(device.app_missing_since) })}</p>
		{/if}
		<p>
			<a href={docsHref('console/add-a-computer', i18n.lang)} target="_blank" rel="noopener noreferrer"
				>{t('device_detail.app_missing_install')}</a
			>
		</p>
	</Notice>
{/if}

{#if device.resources_left?.length && !device.soft_deleted}
	<Notice tone="warning" title={t('device_detail.resources_left_title')} role="note">
		<p>{t('device_detail.resources_left_line')}</p>
		<ul class="dp-left">
			{#each device.resources_left as r, i (i)}
				<li>
					<strong
						>{[resourceType(r.type), r.name || (r.type ? '' : `#${r.id}`)].filter(Boolean).join(' ')}</strong
					>
					{#if r.message}<span class="dp-muted">{r.message}</span>{/if}
				</li>
			{/each}
		</ul>
	</Notice>
{/if}

{#if device.service_key && !device.soft_deleted}
	<ServiceKey {device} serviceKey={device.service_key} />
{/if}

{#if load}
	<PanelSection title={t('device_detail.section_live_metrics')}>
		<Facts items={loadFacts} />
		{#if load.cpuUnmeasured}
			<p class="dp-muted">{t('device_detail.cpu_unmeasured')}</p>
		{/if}
		{#if load.updatedAt}
			<p class="dp-muted">{t('device_detail.metrics_updated')} <Time value={load.updatedAt} /></p>
		{/if}
	</PanelSection>
{:else if !device.remote_target && !device.soft_deleted && source !== 'reports'}
	<PanelSection title={t('device_detail.section_live_metrics')}>
		<p class="dp-muted" data-usage-source={source}>{t(USAGE_SOURCE_TEXT[source])}</p>
	</PanelSection>
{/if}

<PanelSection title={t('device_detail.section_identity')}>
	<Facts items={identityFacts} />
</PanelSection>

{#if device.remote_target}
	<PanelSection title={t('devices.remote_section_connection')}>
		<Facts items={targetFacts} />
	</PanelSection>
{/if}

{#if conn.shown}
	<ConnectionMode {device} view={conn} />
{/if}

{#if (isCompanionDevice(device) || isDesktopDevice(device)) && !device.soft_deleted}
	<UnattendedAccess {device} />
{/if}

<PanelSection title={t('device_detail.section_network')}>
	<Facts items={networkFacts} />
</PanelSection>

<PanelSection title={t('device_detail.section_timestamps')}>
	<Facts items={timeFacts} />
</PanelSection>

<style>
	.dp-muted {
		margin: 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.dp-left {
		margin: var(--space-2) 0 0;
		padding: 0;
		list-style: none;
	}
	.dp-left > li + li {
		margin-top: var(--space-1);
	}
	.dp-left span {
		display: block;
	}
	/* Meters fill the value column up to a readable length */
	.dp-meter {
		flex: 1;
		max-width: 360px;
	}
	/* The site with its Change button after it, wrapping on a narrow panel */
	.dp-site {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
	}
	/* The node's name, the reason under it */
	.dp-via {
		display: flex;
		flex-direction: column;
		gap: 2px;
	}
</style>
