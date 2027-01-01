<!--
  New or edit a device group: its name, how devices join (by hand, by a
  tag, or by their device field values), and who may see it. The tag field
  shows only for a tag group, the conditions only for a field group. A
  field group whose filter names fields the account doesn't see keeps its
  filter: the conditions show read-only, with how many are hidden. A name
  a folder has already gets a warning under the field; saving it is still
  allowed.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { listFields, type FieldDef } from '#lib/api/deviceFields.ts';
	import { saveDeviceGroup, type DeviceGroup } from '#lib/api/devices.ts';
	import { parseCondition, type Condition } from '#lib/devicefields/conditions.ts';
	import { conditionText } from '#lib/devices/fields.ts';
	import { nameTaken } from '#lib/devices/model.ts';
	import { listUserGroups, type UserGroup } from '#lib/api/users.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import ChoiceList from '#lib/ui/ChoiceList.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import ShowWhen from '#lib/ui/ShowWhen.svelte';
	import { createForm } from '#lib/ui/form.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import FieldFilterEditor from './FieldFilterEditor.svelte';

	let {
		group,
		tags,
		folderNames = [],
		onclose,
		onsaved
	}: {
		group: DeviceGroup | null;
		tags: string[];
		/** The folders' names, for the warning about a name both use */
		folderNames?: readonly string[];
		onclose: () => void;
		onsaved: () => void;
	} = $props();

	const uid = $props.id();
	let userGroups = $state.raw<UserGroup[]>([]);
	let groupsState = $state<'loading' | 'ready' | 'error'>('loading');
	/** Who may see the group is managing accounts: user.edit. Without it the lists go back as they are */
	const editsAccess = can('user.edit');

	let fields = $state.raw<FieldDef[]>([]);
	let fieldsState = $state<'loading' | 'ready' | 'error'>('loading');
	$effect(() => {
		listFields().then(
			(list) => {
				fields = list.fields;
				fieldsState = 'ready';
			},
			() => (fieldsState = 'error')
		);
	});
	/** The filter names fields the account doesn't see: it stays as it is */
	const locked = untrack(() => group?.source_type === 'field' && !!group?.filter_locked);
	const hidden = untrack(() => Number(group?.field_filter_hidden_count ?? 0));

	$effect(() => {
		if (!editsAccess) return;
		listUserGroups().then(
			(g) => {
				userGroups = g;
				groupsState = 'ready';
			},
			() => (groupsState = 'error')
		);
	});

	const form = createForm({
		initial: untrack(() => ({
			name: group?.name ?? '',
			kind: (['tag', 'field'].includes(group?.source_type ?? '') ? group?.source_type : 'manual') as
				'manual' | 'tag' | 'field',
			tag: group?.source_type === 'tag' ? (group?.tag_filter ?? '') : '',
			conditions: (group?.source_type === 'field' ? (group?.field_filter ?? []) : []).map(
				parseCondition
			) as Condition[],
			allowedUsers: (group?.allowed_users ?? []).join(', '),
			allowedGroups: [...(group?.allowed_groups ?? [])]
		})),
		validate: (v) => ({
			name: v.name.trim() ? undefined : t('common.name_required'),
			tag: v.kind === 'tag' && !v.tag.trim() ? t('devices.group_tag_required') : undefined,
			conditions:
				v.kind === 'field' && !locked && !v.conditions.length
					? t('customfields.err_group_filter_required')
					: undefined
		}),
		submit: async (v) => {
			const teamId = (group as { team_id?: unknown } | null)?.team_id;
			await saveDeviceGroup({
				guid: group?.guid ?? '',
				name: v.name.trim(),
				source_type: v.kind,
				tag_filter: v.kind === 'tag' ? v.tag.trim() : '',
				...(v.kind === 'field' ? { field_filter: v.conditions.map(conditionText) } : {}),
				allowed_users: v.allowedUsers,
				allowed_groups: v.allowedGroups,
				...(typeof teamId === 'string' && teamId ? { team_id: teamId } : {})
			});
			toast.success(t('devices.group_saved'));
			onsaved();
		}
	});

	const nameClash = $derived(nameTaken(form.values.name, folderNames));

	function toggleGroup(guid: string, on: boolean) {
		const v = form.values;
		v.allowedGroups = on
			? [...v.allowedGroups.filter((g) => g !== guid), guid]
			: v.allowedGroups.filter((g) => g !== guid);
	}
</script>

<Sheet
	title={group ? t('devices.edit_group') : t('devices.create_group')}
	subtitle={tf(
		'devices.group_sheet_desc',
		'A set of devices you can filter the list by, apply access rules to and limit to some people.'
	)}
	status={form.status.message}
	statusTone={form.status.state === 'error' ? 'error' : 'neutral'}
	{onclose}
>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		<Field label={t('devices.group_name')} hint={t('devices.group_name_hint')} error={form.errors.name}>
			{#snippet children(f)}
				<Input {...f} width="medium" maxlength={80} required bind:value={form.values.name} />
			{/snippet}
		</Field>
		{#if nameClash}
			<Notice
				tone="warning"
				class="name-clash"
				role="status"
				message={t('devices.group_name_used_by_folder')}
			/>
		{/if}
		<FormSection title={tf('devices.group_section_members', 'Members')}>
			<ChoiceList
				label={t('customfields.group_kind')}
				choices={[
					{
						value: 'manual',
						title: t('customfields.group_kind_manual'),
						description: tf(
							'devices.dynamic_group_off_hint',
							'When off, you add devices yourself, for example by dragging them onto the group.'
						),
						disabled: locked
					},
					{
						value: 'tag',
						title: t('customfields.group_kind_tag'),
						description: t('devices.dynamic_group_hint'),
						controls: `${uid}-tag`,
						disabled: locked
					},
					{
						value: 'field',
						title: t('customfields.group_kind_field'),
						description: t('customfields.group_kind_field_hint'),
						controls: `${uid}-fields`
					}
				]}
				bind:value={form.values.kind}
			/>
			<ShowWhen id="{uid}-tag" when={form.values.kind === 'tag'}>
				<Field label={t('devices.tag_filter')} hint={t('devices.dynamic_group_hint')} error={form.errors.tag}>
					{#snippet children(f)}
						<Input
							{...f}
							width="medium"
							maxlength={50}
							list="{uid}-tags"
							autocomplete="off"
							bind:value={form.values.tag}
						/>
						<datalist id="{uid}-tags">
							{#each tags as tag (tag)}<option value={tag}></option>{/each}
						</datalist>
					{/snippet}
				</Field>
			</ShowWhen>
			<ShowWhen id="{uid}-fields" when={form.values.kind === 'field'}>
				<div class="block" role="group" aria-labelledby="{uid}-cond">
					<span class="label" id="{uid}-cond">{t('customfields.group_conditions')}</span>
					<p class="hint" id="{uid}-cond-hint">{t('customfields.group_conditions_hint')}</p>
					{#if locked}
						<Notice message={t('customfields.group_hidden_conditions', { count: formatNumber(hidden) })} />
					{:else if fieldsState === 'loading'}
						<p class="hint">{t('common.loading')}</p>
					{:else if fieldsState === 'error'}
						<p class="error" role="alert">{t('organizations.loading_failed')}</p>
					{:else if !fields.length}
						<p class="hint">{t('customfields.group_no_fields')}</p>
					{/if}
					<FieldFilterEditor
						{fields}
						bind:conditions={form.values.conditions}
						disabled={locked}
						describedby="{uid}-cond-hint"
					/>
					{#if form.errors.conditions}<p class="error" role="alert">{form.errors.conditions}</p>{/if}
				</div>
			</ShowWhen>
		</FormSection>
		{#if editsAccess}
			<FormSection title={tf('devices.group_section_access', 'Who can see it')}>
				<Field
					label={t('devices.group_allowed_users')}
					hint={tf(
						'devices.group_allowed_users_hint_list',
						'Usernames, separated by commas. Leave empty to keep the group visible to everyone with device permissions.'
					)}
				>
					{#snippet children(f)}
						<Input {...f} autocomplete="off" spellcheck="false" bind:value={form.values.allowedUsers} />
					{/snippet}
				</Field>
				<div class="block">
					<span class="label" id="{uid}-ug">{t('devices.group_allowed_user_groups')}</span>
					{#if userGroups.length}
						<div role="group" aria-labelledby="{uid}-ug" aria-describedby="{uid}-ug-hint">
							<ul class="pick">
								{#each userGroups as g (g.guid)}
									<li>
										<Checkbox
											label={g.name || g.guid}
											checked={form.values.allowedGroups.includes(g.guid)}
											onchange={(e) => toggleGroup(g.guid, (e.currentTarget as HTMLInputElement).checked)}
										/>
									</li>
								{/each}
							</ul>
						</div>
					{:else if groupsState === 'loading'}
						<p class="hint">{t('common.loading')}</p>
					{:else if groupsState === 'error'}
						<p class="error" role="alert">{t('users.groups_failed')}</p>
					{:else}
						<p class="hint">{t('devices.no_user_groups')}</p>
					{/if}
					<p class="hint" id="{uid}-ug-hint">
						{t('devices.group_allowed_user_groups_hint')}
						<a href={link('/users#user-groups')}>{t('devices.manage_user_groups')}</a>
					</p>
				</div>
			</FormSection>
		{/if}
	</form>
	{#snippet footer()}
		<Button class="sheet-footer-start" onclick={onclose}>{t('actions.cancel')}</Button>
		<Button variant="primary" type="submit" form={form.id} busy={form.busy}>{t('actions.save')}</Button>
	{/snippet}
</Sheet>

<style>
	/* The warning belongs to the name field above it */
	form :global(.name-clash) {
		margin: calc(-1 * var(--space-2)) 0 var(--space-4);
	}
	.block {
		display: flex;
		flex-direction: column;
		gap: var(--space-1);
	}
	.label {
		font-weight: var(--strong);
	}
	.hint {
		margin: 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.error {
		margin: 0;
		color: var(--danger);
		font-size: var(--text-sm);
	}
	.pick {
		margin: 0;
		padding: 0;
		list-style: none;
		border-top: 1px solid var(--rule);
	}
	.pick > li {
		border-bottom: 1px solid var(--rule);
	}
	.pick > li > :global(.check-field) {
		padding-block: var(--row-pad-y);
	}
</style>
