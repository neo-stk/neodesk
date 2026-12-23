<!--
  Members tab: the people in the organization and the invitations. Both
  lists and every action need org.manage_users (the members list also
  user.view); without, the tab says the role cannot see them. An account
  that exists only in the organization (no server account behind it) is
  a sign-in for the NeoDesk client and carries a tag that says so. A server
  account can be made an admin of the organization in its row menu, and
  carries a tag then; owner is the same role in rows of earlier versions.
  An invitation makes such a sign-in: the dialog shows its link once, the
  list shows when it ends and when it was used, and an open one can be
  revoked.
-->
<script lang="ts">
	import {
		removeOrgUser,
		revokeInvitation,
		setOrgMemberRole,
		type OrgInvitation,
		type OrgUser
	} from '#lib/api/orgs.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { invitationState } from '#lib/people/orgs.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Empty from '#lib/ui/Empty.svelte';
	import MenuButton from '#lib/ui/MenuButton.svelte';
	import MenuDivider from '#lib/ui/MenuDivider.svelte';
	import MenuItem from '#lib/ui/MenuItem.svelte';
	import States from '#lib/ui/States.svelte';
	import Table from '#lib/ui/Table.svelte';
	import Tag from '#lib/ui/Tag.svelte';
	import Time from '#lib/ui/Time.svelte';
	import User from '#lib/ui/User.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import type { Column } from '#lib/ui/table.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import AddMemberDialog from './AddMemberDialog.svelte';
	import InviteDialog from './InviteDialog.svelte';

	interface Props {
		orgId: string;
		members: OrgUser[] | null;
		membersError: string | null;
		invitations: OrgInvitation[] | null;
		invitationsError: string | null;
		onmembers: () => void;
		oninvitations: () => void;
	}

	let { orgId, members, membersError, invitations, invitationsError, onmembers, oninvitations }: Props =
		$props();

	const canUsers = can('org.manage_users');
	const canRead = canUsers && can('user.view');

	let adding = $state(false);
	let inviting = $state(false);

	async function revoke(i: OrgInvitation) {
		const ok = await confirm({
			title: t('organizations.revoke_invitation_title'),
			message: t('organizations.revoke_invitation_text'),
			confirmLabel: t('organizations.revoke_invitation'),
			confirmIcon: ICONS.revoke,
			danger: true
		});
		if (!ok) return;
		try {
			await revokeInvitation(orgId, i.id);
			toast.success(t('organizations.invitation_revoked'));
			oninvitations();
		} catch (err) {
			toast.error(
				`${t('organizations.invitation_revoke_failed')} ${err instanceof Error ? err.message : ''}`.trim()
			);
		}
	}

	const isAdmin = (m: OrgUser) => !!m.server_user_id && (m.role === 'admin' || m.role === 'owner');

	async function setAdmin(m: OrgUser, admin: boolean) {
		if (!m.server_user_id) return;
		if (
			admin &&
			!(await confirm({
				title: t('organizations.make_admin'),
				message: t('organizations.make_admin_message', { name: m.username }),
				confirmLabel: t('organizations.make_admin')
			}))
		)
			return;
		try {
			await setOrgMemberRole(orgId, m.server_user_id, admin ? 'admin' : 'user');
			toast.success(
				t(admin ? 'organizations.admin_added' : 'organizations.admin_removed', { name: m.username })
			);
			onmembers();
		} catch (err) {
			toast.error(`${t('organizations.admin_failed')} ${err instanceof Error ? err.message : ''}`.trim());
		}
	}

	async function remove(m: OrgUser) {
		const ok = await confirm({
			title: t('organizations.remove_from_org'),
			message: t('organizations.confirm_remove_user_named', { name: m.username }),
			confirmLabel: t('organizations.remove_from_org'),
			confirmIcon: ICONS.unlink,
			danger: true
		});
		if (!ok) return;
		try {
			await removeOrgUser(orgId, m.id);
			toast.success(t('organizations.user_removed'));
			onmembers();
		} catch (err) {
			toast.error(`${t('organizations.remove_failed')} ${err instanceof Error ? err.message : ''}`.trim());
		}
	}

	const memberColumns = $derived<Column<OrgUser>[]>([
		{
			id: 'username',
			label: t('organizations.username'),
			cell: nameCell,
			sortValue: (m) => m.username.toLowerCase()
		},
		{ id: 'email', label: t('organizations.email'), cell: emailCell },
		{
			id: 'last_login',
			label: t('organizations.last_login'),
			cell: lastCell,
			sortValue: (m) => m.last_login ?? ''
		},
		...(canUsers
			? [
					{
						id: 'actions',
						label: t('organizations.actions'),
						labelHidden: true,
						cell: memberMenu,
						align: 'actions' as const
					}
				]
			: [])
	]);

	const inviteColumns = $derived<Column<OrgInvitation>[]>([
		{ id: 'email', label: t('organizations.email'), cell: inviteEmailCell },
		{
			id: 'expires',
			label: t('organizations.expires'),
			cell: expiresCell,
			sortValue: (i) => i.expires_at ?? ''
		},
		{ id: 'used', label: t('organizations.used'), cell: usedCell, sortValue: (i) => i.used_at ?? '' },
		{
			id: 'actions',
			label: t('organizations.actions'),
			labelHidden: true,
			cell: inviteActions,
			align: 'actions' as const
		}
	]);
</script>

{#snippet nameCell(m: OrgUser)}<User
		user={m.server_user_id ? { id: m.server_user_id, username: m.username } : m.username}
		avatar
	/>{#if !m.server_user_id}
		<Tag label={t('organizations.client_signin')} />{:else if isAdmin(m)}
		<Tag label={t('organizations.admin_tag')} />{/if}{#if m.display_name}<span class="cell-sub"
			>{m.display_name}</span
		>{/if}{/snippet}
{#snippet emailCell(m: OrgUser)}{#if m.email}{m.email}{:else}<Empty />{/if}{/snippet}
{#snippet lastCell(m: OrgUser)}<Time value={m.last_login} empty={t('users.never')} />{/snippet}
{#snippet memberMenu(m: OrgUser)}<MenuButton
		kebab
		label={t('organizations.actions_for', { name: m.username })}
	>
		{#if m.server_user_id}
			<MenuItem class="act-admin" icon={ICONS.access_policy} onselect={() => void setAdmin(m, !isAdmin(m))}
				>{t(isAdmin(m) ? 'organizations.remove_admin' : 'organizations.make_admin')}</MenuItem
			>
			<MenuDivider />
		{/if}
		<MenuItem class="act-remove" icon={ICONS.unlink} danger onselect={() => void remove(m)}
			>{t('organizations.remove_from_org')}</MenuItem
		>
	</MenuButton>{/snippet}

{#snippet inviteEmailCell(i: OrgInvitation)}{#if i.email}{i.email}{:else}<Empty />{/if}{/snippet}
{#snippet expiresCell(i: OrgInvitation)}<Time value={i.expires_at} relative={false} />{/snippet}
{#snippet usedCell(i: OrgInvitation)}<Time value={i.used_at} empty={t('organizations.not_used')} />{/snippet}
{#snippet inviteActions(i: OrgInvitation)}{#if invitationState(i) !== 'used'}<Button
			size="sm"
			variant="danger-quiet"
			class="act-revoke"
			aria-label="{t('organizations.revoke_invitation')}: {i.email || i.id}"
			onclick={() => void revoke(i)}>{t('organizations.revoke_invitation')}</Button
		>{/if}{/snippet}

<section class="section" aria-label={t('organizations.users')}>
	{#if canUsers}
		<div class="section-head lead">
			<Button class="add-member" variant="primary" icon={ICONS.add} onclick={() => (adding = true)}
				>{t('organizations.add_user')}</Button
			>
		</div>
	{/if}
	{#if !canRead}
		<States message={t('organizations.no_permission')} />
	{:else if membersError}
		<States kind="error" message={membersError} onretry={onmembers} />
	{:else if members && !members.length}
		<States message={t('organizations.no_users')} />
	{:else}
		<Table
			rows={members ?? []}
			columns={memberColumns}
			key={(m) => m.id}
			label={t('organizations.users')}
			loading={!members}
		/>
	{/if}
</section>

<section class="section" id="section-invitations" aria-labelledby="org-invitations-title">
	<div class="section-head">
		<h2 id="org-invitations-title">{t('organizations.invitations')}</h2>
		{#if canUsers}
			<Button class="create-invite" icon={ICONS.add} onclick={() => (inviting = true)}
				>{t('organizations.create_invitation')}</Button
			>
		{/if}
	</div>
	<p class="section-note">{t('organizations.invitations_note')}</p>
	{#if !canUsers}
		<States message={t('organizations.no_permission')} />
	{:else if invitationsError}
		<States kind="error" message={invitationsError} onretry={oninvitations} />
	{:else if invitations && !invitations.length}
		<States message={t('organizations.no_invitations')} />
	{:else}
		<Table
			rows={invitations ?? []}
			columns={inviteColumns}
			key={(i) => i.id}
			label={t('organizations.invitations')}
			loading={!invitations}
		/>
	{/if}
</section>

{#if adding}
	<AddMemberDialog
		{orgId}
		onclose={() => (adding = false)}
		onsaved={() => {
			adding = false;
			onmembers();
		}}
	/>
{/if}
{#if inviting}
	<InviteDialog
		{orgId}
		onclose={() => (inviting = false)}
		onsaved={() => {
			inviting = false;
			oninvitations();
		}}
	/>
{/if}

<style>
	.section :global(.cell-sub) {
		display: block;
		padding-inline-start: calc(24px + var(--space-2));
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
</style>
