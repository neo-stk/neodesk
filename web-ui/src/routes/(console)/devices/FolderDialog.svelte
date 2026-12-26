<!--
  New or edit a folder: name, colour, and who may see it (usernames and
  user groups; empty means everyone with device permissions), and on a
  server with sites the site its devices are pinned to. A short form, so a
  centred dialog. A name a device group has already gets a warning under
  the field; saving it is still allowed.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { createFolder, updateFolder, type Folder, type FolderInput } from '#lib/api/devices.ts';
	import { nameTaken } from '#lib/devices/model.ts';
	import { listSites, setFolderSite, type Site } from '#lib/api/sites.ts';
	import { listUserGroups, type UserGroup } from '#lib/api/users.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Select from '#lib/ui/Select.svelte';
	import { createForm } from '#lib/ui/form.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';

	let {
		folder,
		groupNames = [],
		onclose,
		onsaved
	}: {
		folder: Folder | null;
		/** The device groups' names, for the warning about a name both use */
		groupNames?: readonly string[];
		onclose: () => void;
		onsaved: () => void;
	} = $props();

	const uid = $props.id();
	/** The colours the old console offered */
	const COLORS = ['#6366f1', '#22c55e', '#f59e0b', '#ef4444', '#8b5cf6', '#06b6d4', '#ec4899', '#64748b'];
	/** What a screen reader says for each colour: its name, not its hex code */
	const COLOR_NAMES: Record<string, () => string> = {
		'#6366f1': () => t('folders.color_indigo'),
		'#22c55e': () => t('folders.color_green'),
		'#f59e0b': () => t('folders.color_amber'),
		'#ef4444': () => t('folders.color_red'),
		'#8b5cf6': () => t('folders.color_violet'),
		'#06b6d4': () => t('folders.color_cyan'),
		'#ec4899': () => t('folders.color_pink'),
		'#64748b': () => t('folders.color_gray')
	};

	let userGroups = $state.raw<UserGroup[]>([]);
	let groupsLoaded = $state(false);
	let groupsFailed = $state(false);
	/** Who may see the folder is managing accounts: user.edit */
	const editsAccess = can('user.edit');

	$effect(() => {
		if (!editsAccess) {
			groupsLoaded = true;
			return;
		}
		listUserGroups().then(
			(g) => {
				userGroups = g;
				groupsLoaded = true;
			},
			() => (groupsFailed = true)
		);
	});

	/* Sites, on a server that has any: the folder's devices can be pinned to one */
	let sites = $state.raw<Site[]>([]);
	$effect(() => {
		listSites().then(
			(l) => (sites = l.sites),
			() => (sites = [])
		);
	});
	const siteOptions = $derived([
		{ value: '', label: t('sites.pin_none') },
		...sites.map((s) => ({ value: s.id, label: s.org_name ? `${s.name} (${s.org_name})` : s.name }))
	]);

	/** The access lists the dialog opened with */
	const listed = untrack(() => ({
		users: (folder?.allowed_users ?? []).join(', '),
		groups: [...(folder?.allowed_groups ?? [])]
	}));

	/** The access lists that changed: one nobody touched stays as the server has it */
	function changedLists(users: string, groups: string[]): FolderInput {
		const same = groups.length === listed.groups.length && groups.every((g) => listed.groups.includes(g));
		return {
			...(users !== listed.users && { allowed_users: users }),
			...(!same && { allowed_groups: groups })
		};
	}

	const form = createForm({
		initial: untrack(() => ({
			name: folder?.name ?? '',
			color:
				folder?.color && COLORS.includes(folder.color)
					? folder.color
					: (folder?.color ?? COLORS[0] ?? '#6366f1'),
			allowedUsers: listed.users,
			allowedGroups: [...listed.groups],
			site: folder?.site_id ?? ''
		})),
		validate: (v) => ({ name: v.name.trim() ? undefined : t('folders.name_required') }),
		submit: async (v) => {
			const body = {
				name: v.name.trim(),
				color: v.color,
				...changedLists(v.allowedUsers, v.allowedGroups)
			};
			let id = folder?.id;
			if (folder) await updateFolder(folder.id, body);
			else id = (await createFolder(body)).id;
			if (id !== undefined && sites.length && v.site !== (folder?.site_id ?? ''))
				await setFolderSite(id, v.site);
			toast.success(folder ? t('folders.updated') : t('folders.created'));
			onsaved();
		}
	});

	const nameClash = $derived(nameTaken(form.values.name, groupNames));

	function toggleGroup(guid: string, on: boolean) {
		const v = form.values;
		v.allowedGroups = on
			? [...v.allowedGroups.filter((g) => g !== guid), guid]
			: v.allowedGroups.filter((g) => g !== guid);
	}
</script>

<Dialog title={folder ? t('folders.edit') : t('folders.create')} {onclose}>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		<Field label={t('folders.name')} error={form.errors.name}>
			{#snippet children(f)}
				<Input {...f} maxlength={50} required bind:value={form.values.name} />
			{/snippet}
		</Field>
		{#if nameClash}
			<Notice tone="warning" class="name-clash" role="status" message={t('folders.name_used_by_group')} />
		{/if}
		<div class="block">
			<span class="label" id="{uid}-color">{t('folders.color')}</span>
			<div class="swatches" role="radiogroup" aria-labelledby="{uid}-color">
				{#each COLORS as c (c)}
					<label class="swatch" style:--swatch={c}>
						<input
							type="radio"
							name="{uid}-color"
							value={c}
							aria-label={COLOR_NAMES[c]?.() ?? c}
							bind:group={form.values.color}
						/>
					</label>
				{/each}
			</div>
		</div>
		{#if sites.length}
			<Field label={t('sites.site')} hint={t('sites.folder_pin_hint')} width="medium">
				{#snippet children(f)}
					<Select {...f} options={siteOptions} bind:value={form.values.site} />
				{/snippet}
			</Field>
		{/if}
		{#if editsAccess}
			<Field label={t('devices.group_allowed_users')} hint={t('folders.allowed_users_hint')}>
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
				{:else if groupsFailed}
					<p class="error" role="alert">{t('users.groups_failed')}</p>
				{:else if groupsLoaded}
					<p class="hint">
						{t('devices.no_user_groups')}
						<a href={link('/users#user-groups')}>{t('devices.manage_user_groups')}</a>
					</p>
				{/if}
				<p class="hint" id="{uid}-ug-hint">{t('folders.allowed_user_groups_hint')}</p>
			</div>
		{/if}
		<FormStatus status={form.status} />
	</form>
	{#snippet footer()}
		<Button onclick={onclose}>{t('actions.cancel')}</Button>
		<Button variant="primary" type="submit" form={form.id} busy={form.busy}>{t('actions.save')}</Button>
	{/snippet}
</Dialog>

<style>
	/* The warning belongs to the name field above it */
	form :global(.name-clash) {
		margin: calc(-1 * var(--space-2)) 0 var(--space-4);
	}
	.block {
		display: flex;
		flex-direction: column;
		gap: var(--space-1);
		margin-bottom: var(--space-4);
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
	.swatches {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
	.swatch {
		position: relative;
		display: block;
		width: 28px;
		height: 28px;
		border: 1px solid var(--rule);
		border-radius: var(--radius);
		background: var(--swatch);
		cursor: pointer;
	}
	.swatch input {
		position: absolute;
		inset: 0;
		width: 100%;
		height: 100%;
		margin: 0;
		opacity: 0;
		cursor: pointer;
	}
	.swatch:has(input:checked) {
		outline: 2px solid var(--text);
		outline-offset: 2px;
	}
	.swatch:has(input:focus-visible) {
		outline: var(--focus-ring);
		outline-offset: 2px;
	}
	@media (pointer: coarse) {
		.swatch {
			width: 44px;
			height: 44px;
		}
	}
	.pick {
		max-height: 260px;
		margin: 0;
		overflow-y: auto;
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
