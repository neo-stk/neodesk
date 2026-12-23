<!--
  Settings › Device fields (device.fields_edit with an admin role or
  server.config, as tabAllowed says; filling in values on a device needs
  only device.fields_edit): the fields every device has, such as the
  customer, the contract or the warranty date, defined here and filled in
  on the device page. One section per scope (lib/devicefields/ScopeSection.svelte),
  for the accounts that define fields (can_manage_server):

    1. Server fields
    2. One per organization        the organizations with fields, and those
                                   added with "Fields for an organization"

  An organization's owners and admins define its fields on its own page
  (organizations/[id]/DeviceFieldsTab.svelte).

  The server's section also turns tags written name:value into fields
  (TagConversionSheet). Organization names come from the organization list
  (GET /api/panel/org); without it the ID shows. Someone who may set values
  but define no field reads one sentence.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { listFields, type FieldList } from '#lib/api/deviceFields.ts';
	import { listConnections } from '#lib/api/wazuh.ts';
	import { listOrgs } from '#lib/api/orgs.ts';
	import ScopeSection from '#lib/devicefields/ScopeSection.svelte';
	import TagConversionSheet from '#lib/devicefields/TagConversionSheet.svelte';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Select from '#lib/ui/Select.svelte';
	import States from '#lib/ui/States.svelte';
	import SettingsBody from '#lib/ui/settings/SettingsBody.svelte';
	import SettingsGroup from '#lib/ui/settings/SettingsGroup.svelte';

	const allowed = can('device.fields_edit');

	let list = $state.raw<FieldList | null>(null);
	let loadError = $state('');
	let keeperNames = $state.raw<Record<string, string>>({});
	const readKeepers = $derived(
		can('server.config') && list?.fields.some((f) => f.kept_by.startsWith('wazuh:'))
	);
	$effect(() => {
		if (!readKeepers) return;
		const request = new AbortController();
		void listConnections(request.signal)
			.then(({ connections }) => {
				if (!request.signal.aborted)
					keeperNames = Object.fromEntries(connections.map((c) => [`wazuh:${c.id}`, c.name]));
			})
			.catch(() => {});
		return () => {
			request.abort();
			keeperNames = {};
		};
	});
	let orgNames = $state.raw<Map<string, string>>(new Map());
	/** Organizations added with "Fields for an organization" that have no field yet */
	let added = $state<string[]>([]);
	let converting = $state(false);
	let pick = $state('');

	async function load(): Promise<void> {
		try {
			list = await listFields();
			loadError = '';
		} catch (err) {
			loadError = err instanceof Error && err.message ? err.message : t('errors.server_error');
		}
	}

	$effect(() => {
		if (!allowed) return;
		untrack(() => {
			void load();
			listOrgs()
				.then((orgs) => (orgNames = new Map(orgs.map((o) => [o.id, o.name || o.id]))))
				.catch(() => (orgNames = new Map()));
		});
	});

	const orgName = (id: string) => orgNames.get(id) ?? id;

	/** The organizations with a section, in name order */
	const orgScopes = $derived.by(() => {
		if (!list) return [] as string[];
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- built anew on each run, never changed after
		const ids = new Set<string>();
		if (list.canManageServer) {
			for (const f of list.fields) if (f.org_id) ids.add(f.org_id);
			for (const id of added) ids.add(id);
		}
		return [...ids].sort((a, b) => orgName(a).localeCompare(orgName(b)));
	});

	/** Organizations a server-level role can add a section for */
	const addable = $derived(
		list?.canManageServer ? [...orgNames.entries()].filter(([id]) => !orgScopes.includes(id)) : []
	);

	const manages = $derived(!!list && list.canManageServer);
	const allKeys = $derived(new Set((list?.fields ?? []).map((f) => f.key)));

	const sections = $derived([
		...(list?.canManageServer
			? [{ id: 'device-fields-server', label: tf('customfields.server_title', 'Server fields') }]
			: []),
		...orgScopes.map((id) => ({ id: `device-fields-org-${id}`, label: orgName(id) }))
	]);

	function addOrg() {
		if (pick && !added.includes(pick)) added = [...added, pick];
		pick = '';
	}
</script>

{#if !allowed}
	<States message={t('settings.page.admin_only')} />
{:else if loadError && !list}
	<States kind="error" message={loadError} onretry={() => void load()} />
{:else if !list}
	<States kind="loading" />
{:else if !manages}
	<States
		message={tf(
			'customfields.cannot_define',
			'You can set the values of device fields on the device page. Fields are defined by server-level roles and by the owners and admins of an organization.'
		)}
	/>
{:else}
	<SettingsBody saveModel="none" {sections}>
		{#if list.canManageServer}
			<ScopeSection
				id="device-fields-server"
				orgId=""
				title={tf('customfields.server_title', 'Server fields')}
				description={tf('customfields.server_desc', 'Every device of this server has these fields.')}
				{list}
				{keeperNames}
				onchange={(l) => (list = l)}
				onreload={load}
			>
				{#snippet more()}
					<Button size="sm" icon="sell" id="device-fields-tags" onclick={() => (converting = true)}
						>{tf('customfields.tags_button', 'Turn tags into fields')}</Button
					>
				{/snippet}
			</ScopeSection>
		{/if}
		{#each orgScopes as id (id)}
			<ScopeSection
				id="device-fields-org-{id}"
				orgId={id}
				title={orgName(id)}
				description={tf(
					'customfields.org_desc',
					'Only the devices of {org} have these fields, and only its members and the server-level roles see them.',
					{
						org: orgName(id)
					}
				)}
				{list}
				{keeperNames}
				onchange={(l) => (list = l)}
				onreload={load}
			/>
		{/each}
		{#if addable.length}
			<SettingsGroup
				id="device-fields-add-org"
				title={tf('customfields.org_add_title', 'Fields for an organization')}
				description={tf('customfields.org_add_desc', 'Fields only the devices of one organization have.')}
			>
				<div class="add-org" data-search-skip>
					<Field
						id="device-fields-org-pick"
						label={tf('customfields.org_pick', 'Organization')}
						width="medium"
					>
						{#snippet children(f)}
							<Select
								{...f}
								options={[
									{ value: '', label: tf('customfields.org_pick_none', 'Pick an organization') },
									...addable.map(([value, label]) => ({ value, label }))
								]}
								bind:value={pick}
							/>
						{/snippet}
					</Field>
					<Button size="sm" disabled={!pick} onclick={addOrg}
						>{tf('customfields.org_add', 'Add its fields')}</Button
					>
				</div>
			</SettingsGroup>
		{/if}
	</SettingsBody>
{/if}

{#if converting && list}
	<TagConversionSheet
		limits={list.limits}
		taken={allKeys}
		onclose={() => (converting = false)}
		ondone={async () => {
			converting = false;
			await load();
		}}
	/>
{/if}

<style>
	.add-org {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-end;
		gap: var(--space-2) var(--space-3);
		padding: var(--space-3) var(--row-pad-x);
	}
</style>
