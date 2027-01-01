<!--
  One organization (/organizations/:id). Tabs: Members (people and
  invitations), Devices (assigned devices and linked groups), Address book
  (contacts shared with members), Device fields (the fields only its
  devices have, for the accounts that define them) and Settings (stored
  connection settings, every stored value, delete). An owner or admin of
  the organization without user.view gets Device fields alone. The side column has its details and what
  belongs to it elsewhere (policies, support packages).

  Each list asks only when the role may read it: members need user.view and
  org.manage_users, invitations org.manage_users; without, the tab says so
  instead of asking. Writes by permission: org.edit (details, settings,
  address book), org.delete, org.manage_users (people, invitations),
  org.manage_devices (devices), device.edit (a new device group).

  URL: #users, #devices, #address-book, #device-fields, #settings keep the open tab;
  #invitations and #device-groups open the tab they are on.
-->
<script lang="ts">
	import { formatWords } from '#lib/i18n/format.ts';
	import { tick, untrack } from 'svelte';
	import { SvelteSet } from 'svelte/reactivity';
	import { page } from '$app/state';
	import { replaceState } from '$app/navigation';
	import { ApiError } from '#lib/api/client.ts';
	import {
		getOrg,
		listInvitations,
		listOrgDevices,
		listOrgGroups,
		listOrgUsers,
		type OrgDevice,
		type OrgDeviceGroup,
		type OrgInvitation,
		type OrgUser,
		type OrgUserGroup,
		type Organization
	} from '#lib/api/orgs.ts';
	import { listContracts, type Contract } from '#lib/api/billing.ts';
	import { definesFieldsOf, listFields, type FieldList } from '#lib/api/deviceFields.ts';
	import { t, tn } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import OrgDialog from '#lib/people/OrgDialog.svelte';
	import { openInvitations, orgContracts } from '#lib/people/orgs.ts';
	import { onRefresh, setPageTitle } from '#lib/shell/page.svelte.ts';
	import { can, session } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Facts from '#lib/ui/Facts.svelte';
	import ListRow from '#lib/ui/ListRow.svelte';
	import ReadOnlyHint from '#lib/ui/ReadOnlyHint.svelte';
	import RowList from '#lib/ui/RowList.svelte';
	import States from '#lib/ui/States.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Tabs from '#lib/ui/Tabs.svelte';
	import Time from '#lib/ui/Time.svelte';
	import ValueCopy from '#lib/ui/ValueCopy.svelte';
	import { ICONS } from '#lib/util/icons.ts';
	import AddressBookTab from './AddressBookTab.svelte';
	import DeviceFieldsTab from './DeviceFieldsTab.svelte';
	import DevicesTab from './DevicesTab.svelte';
	import MembersTab from './MembersTab.svelte';
	import SettingsTab from './SettingsTab.svelte';
	import { isAdminRole } from '#lib/rules/access.ts';

	const orgId = $derived(page.params.id ?? '');

	const canEdit = can('org.edit');
	const canUsers = can('org.manage_users');
	const canView = can('user.view');
	const canReadMembers = canUsers && canView;
	const canFields = can('device.view') && can('device.fields_edit');
	/** /policies/<id> lets in the administrator roles (requireAdmin in routes/policies.routes.js) */
	const canPolicies = isAdminRole(session.user?.role);

	/* ── Tabs in the hash ── */

	const TABS = ['users', 'devices', 'address-book', 'device-fields', 'settings'] as const;
	type Tab = (typeof TABS)[number];
	const ALIASES: Record<string, Tab> = { invitations: 'users', 'device-groups': 'devices' };

	function tabFromHash(hash: string): Tab {
		const h = hash.replace(/^#/, '');
		const name = ALIASES[h] ?? h;
		if (!canView) return 'device-fields';
		return (TABS as readonly string[]).includes(name) ? (name as Tab) : 'users';
	}

	let tab = $state<Tab>(untrack(() => tabFromHash(page.url.hash)));
	const opened = new SvelteSet<Tab>([untrack(() => tab)]);

	function setTab(next: Tab) {
		tab = next;
		opened.add(next);
	}
	/** The section a legacy hash points at, scrolled to once */
	const jumpTo = untrack(() => {
		const h = page.url.hash.replace(/^#/, '');
		return h === 'invitations' || h === 'device-groups' ? h : null;
	});

	function pickTab(id: string) {
		setTab(tabFromHash(id));
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- a one-off address for replaceState
		const url = new URL(location.href);
		url.hash = tab;
		// This page's own address with another tab in the hash
		// eslint-disable-next-line svelte/no-navigation-without-resolve
		replaceState(url, page.state);
	}

	// A link to another tab of this page (or Back over a hash) changes only the hash
	$effect(() => {
		const onHash = () => setTab(tabFromHash(location.hash));
		window.addEventListener('hashchange', onHash);
		return () => window.removeEventListener('hashchange', onHash);
	});

	/* ── Data ── */

	let org = $state.raw<Organization | null>(null);
	let headerError = $state<string | null>(null);
	let members = $state.raw<OrgUser[] | null>(null);
	let membersError = $state<string | null>(null);
	let invitations = $state.raw<OrgInvitation[] | null>(null);
	let invitationsError = $state<string | null>(null);
	let devices = $state.raw<OrgDevice[] | null>(null);
	let devicesError = $state<string | null>(null);
	let deviceGroups = $state.raw<OrgDeviceGroup[] | null>(null);
	let userGroups = $state.raw<OrgUserGroup[]>([]);
	let groupsError = $state<string | null>(null);
	let contracts = $state.raw<Contract[]>([]);
	let fields = $state.raw<FieldList | null>(null);
	let fieldsError = $state<string | null>(null);

	const failed = (err: unknown) =>
		err instanceof ApiError && err.status === 403
			? t('organizations.no_permission')
			: t('organizations.loading_failed');

	async function loadHeader(): Promise<boolean> {
		try {
			org = await getOrg(orgId);
			headerError = null;
			return true;
		} catch (err) {
			headerError =
				err instanceof ApiError && err.status === 404
					? t('organizations.org_not_found')
					: t('organizations.org_load_failed');
			return false;
		}
	}

	async function loadMembers() {
		if (!canReadMembers) return;
		try {
			members = await listOrgUsers(orgId);
			membersError = null;
		} catch (err) {
			membersError = failed(err);
		}
	}

	async function loadInvitations() {
		if (!canUsers) return;
		try {
			invitations = await listInvitations(orgId);
			invitationsError = null;
		} catch (err) {
			invitationsError = failed(err);
		}
	}

	async function loadDevices() {
		try {
			devices = await listOrgDevices(orgId);
			devicesError = null;
		} catch (err) {
			devicesError = failed(err);
		}
	}

	async function loadGroups() {
		try {
			const g = await listOrgGroups(orgId);
			deviceGroups = g.deviceGroups;
			userGroups = g.userGroups;
			groupsError = null;
		} catch (err) {
			groupsError = failed(err);
		}
		if (can('billing.view')) {
			listContracts().then(
				(c) =>
					(contracts = orgContracts(
						c,
						orgId,
						(deviceGroups ?? []).map((g) => g.guid)
					)),
				() => undefined // extra context here; the billing page reports its own errors
			);
		}
	}

	async function loadFields() {
		if (!canFields) return;
		try {
			fields = await listFields();
			fieldsError = null;
		} catch (err) {
			fieldsError = failed(err);
		}
	}

	async function loadAll() {
		const ok = await loadHeader();
		if (!ok) return;
		void loadFields();
		if (!canView) return;
		// Everything at once: the devices table waits for the members only for their names
		void loadMembers();
		void loadInvitations();
		void loadDevices();
		void loadGroups();
	}

	$effect(() => {
		void orgId;
		untrack(() => void loadAll());
	});
	$effect(() => onRefresh(() => void loadAll()));

	$effect(() => {
		setPageTitle(org?.name || t('organizations.detail'));
		return () => setPageTitle(null);
	});

	// Once the lists above and in the section have answered, so nothing moves it afterwards
	let jumped = false;
	const jumpReady = $derived(
		!!org &&
			(jumpTo === 'invitations'
				? (!canReadMembers || !!members || !!membersError) &&
					(!canUsers || !!invitations || !!invitationsError)
				: (!!devices || !!devicesError) && (!!deviceGroups || !!groupsError))
	);
	$effect(() => {
		if (!jumpTo || jumped || !jumpReady) return;
		jumped = true;
		void tick().then(() =>
			requestAnimationFrame(() =>
				document.getElementById(`section-${jumpTo}`)?.scrollIntoView({ block: 'start' })
			)
		);
	});

	/* ── Side column ── */

	const sideCounts = $derived.by(() => {
		// One sentence once every list this role reads has answered (a failed one is left out)
		const pending =
			(canReadMembers && !members && !membersError) ||
			(canUsers && !invitations && !invitationsError) ||
			(!devices && !devicesError);
		if (pending) return '';
		const parts: string[] = [];
		if (members)
			parts.push(tn('organizations.users_count_one', 'organizations.users_count_other', members.length));
		if (devices)
			parts.push(tn('organizations.devices_count_one', 'organizations.devices_count_other', devices.length));
		if (invitations) {
			const n = openInvitations(invitations);
			parts.push(tn('organizations.open_invitations_one', 'organizations.open_invitations_other', n));
		}
		if (!parts.length) return '';
		return t('organizations.side_counts', { list: formatWords(parts) });
	});

	let editing = $state(false);

	const definesFields = $derived(!!fields && definesFieldsOf(fields, orgId));

	const tabs = $derived([
		{ id: 'users', label: t('organizations.users') },
		{ id: 'devices', label: t('organizations.devices') },
		{ id: 'address-book', label: t('organizations.address_book') },
		...(definesFields ? [{ id: 'device-fields', label: t('customfields.tab_title') }] : []),
		{ id: 'settings', label: t('organizations.settings') }
	]);
</script>

{#snippet fieldsPanel(o: Organization)}
	{#if fields && definesFields}
		<DeviceFieldsTab org={o} list={fields} onchange={(l) => (fields = l)} onreload={loadFields} />
	{:else if fields || !canFields}
		<States message={t('organizations.no_permission')} />
	{:else if fieldsError}
		<States kind="error" message={fieldsError} onretry={() => void loadFields()} />
	{:else}
		<States kind="loading" />
	{/if}
{/snippet}
{#snippet slugValue()}<ValueCopy value={org?.slug} copy={false} />{/snippet}
{#snippet createdValue()}<Time value={org?.created_at} relative={false} kind="date" />{/snippet}
{#snippet idValue()}<ValueCopy value={orgId} label={t('organizations.org_id')} />{/snippet}

<div class="page page-wide org-detail-page">
	<div class="page-head">
		<h1>{org?.name || t('organizations.detail')}</h1>
		{#if canEdit && org}
			<div class="page-actions">
				<Button class="edit-org" icon={ICONS.edit} onclick={() => (editing = true)}>{t('common.edit')}</Button
				>
			</div>
		{/if}
		{#if canView}<p class="page-description">{t('organizations.detail_description')}</p>{/if}
	</div>
	{#if canView}
		<ReadOnlyHint
			writes={['org.edit', 'org.delete', 'org.manage_users', 'org.manage_devices', 'device.edit']}
		/>
	{/if}

	{#if headerError}
		<States kind="error" message={headerError} onretry={() => void loadAll()} />
	{:else if !org}
		<States kind="loading" />
	{:else}
		{@const o = org}
		<div class="page-cols">
			<div class="page-main">
				{#if !canView}
					{@render fieldsPanel(o)}
				{:else}
					<Tabs {tabs} value={tab} label={t('organizations.detail')} onchange={pickTab}>
						{#snippet children(current)}
							<!-- A tab opened once stays mounted (hidden), so unsaved edits survive a look at another tab -->
							<div class="tab-panel" hidden={current !== 'users'}>
								<MembersTab
									{orgId}
									{members}
									{membersError}
									{invitations}
									{invitationsError}
									onmembers={() => void loadMembers()}
									oninvitations={() => void loadInvitations()}
								/>
							</div>
							{#if opened.has('devices')}
								<div class="tab-panel" hidden={current !== 'devices'}>
									<DevicesTab
										org={o}
										{devices}
										{devicesError}
										{members}
										{deviceGroups}
										{userGroups}
										{groupsError}
										ondevices={() => void loadDevices()}
										ongroups={() => void loadGroups()}
									/>
								</div>
							{/if}
							{#if opened.has('address-book')}
								<div class="tab-panel" hidden={current !== 'address-book'}><AddressBookTab {orgId} /></div>
							{/if}
							{#if opened.has('device-fields')}
								<div class="tab-panel" hidden={current !== 'device-fields'}>{@render fieldsPanel(o)}</div>
							{/if}
							{#if opened.has('settings')}
								<div class="tab-panel" hidden={current !== 'settings'}>
									<SettingsTab org={o} {canPolicies} />
								</div>
							{/if}
						{/snippet}
					</Tabs>
				{/if}
			</div>

			<aside class="page-side" aria-labelledby="org-details-title">
				<section class="section" aria-labelledby="org-details-title">
					<h2 id="org-details-title">{t('organizations.details_title')}</h2>
					<p class="side-counts" aria-live="polite">{sideCounts}</p>
					<Facts
						items={[
							{ label: t('organizations.slug'), value: slugValue },
							{ label: t('organizations.created'), value: createdValue },
							{ label: t('organizations.logo_url'), value: o.logo_url },
							{ label: t('organizations.org_id'), value: idValue }
						]}
					/>
				</section>

				{#if canPolicies || contracts.length}
					<section class="section" aria-labelledby="org-related-title">
						<h2 id="org-related-title">{t('organizations.related_title')}</h2>
						<RowList>
							{#if canPolicies}
								<ListRow
									title={t('nav.policies')}
									sub={t('organizations.related_policies_sub')}
									href={link(`/policies/${encodeURIComponent(orgId)}`)}
								/>
							{/if}
							{#each contracts as c (c.id)}
								{#snippet contractSub()}{c.target_type === 'org'
										? t('organizations.billing_for_org')
										: t('organizations.billing_for_group', {
												name: c.target_name || c.target_key
											})}{#if c.status},
										<Status
											tone={c.status}
											label={t(`commercialization.status.${c.status}`) ===
											`commercialization.status.${c.status}`
												? c.status
												: t(`commercialization.status.${c.status}`)}
										/>{/if}{/snippet}
								<ListRow
									title={c.package_name || t('organizations.billing_package')}
									sub={contractSub}
									href={link('/billing')}
								/>
							{/each}
						</RowList>
					</section>
				{/if}
			</aside>
		</div>
	{/if}
</div>

{#if editing && org}
	<OrgDialog
		{org}
		onclose={() => (editing = false)}
		onsaved={() => {
			editing = false;
			void loadHeader();
		}}
	/>
{/if}

<style>
	/* The column's gap separates the panel from the tabs; this brings it to
	   the same distance as on the other tabbed pages */
	.tab-panel {
		display: flex;
		flex-direction: column;
		gap: var(--space-6);
		margin-top: calc(var(--space-5) - var(--space-6));
	}
	.side-counts {
		margin: 0;
	}
	.side-counts:empty {
		display: none;
	}
</style>
