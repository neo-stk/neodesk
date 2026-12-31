<!--
  Making a custom role or renaming one (console/routes/permissions/custom.go).
  New role: a name, a description and what it starts from, no permissions
  or a copy of what another role has now (any role, built-in or custom).
  Copy is New role with the role to copy chosen. Rename changes the name
  and the description of a custom role; its stable name stays. A refusal
  of the server shows in the dialog in the console's language.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { ApiError } from '#lib/api/client.ts';
	import { createRole, updateRole, type CustomRoleAnswer, type RoleInfo } from '#lib/api/roles.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { ROLE_DESCRIPTION_MAX, ROLE_LABEL_MAX, roleErrorText } from '#lib/people/permissions.ts';
	import Button from '#lib/ui/Button.svelte';
	import ChoiceList from '#lib/ui/ChoiceList.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Textarea from '#lib/ui/Textarea.svelte';
	import { roleLabel } from '#lib/people/users.ts';

	interface Props {
		mode: 'create' | 'rename';
		/** Every role, for the role to copy */
		roles: readonly RoleInfo[];
		/** Rename: the custom role. Create: the role to copy, none for an empty role */
		role?: RoleInfo | null;
		onsaved: (answer: CustomRoleAnswer) => void;
		onclose: () => void;
	}

	let { mode, roles, role = null, onsaved, onclose }: Props = $props();

	const start = untrack(() => ({ mode, role }));
	const copying = start.mode === 'create' && !!start.role;

	let label = $state(
		start.mode === 'rename'
			? (start.role?.label ?? '')
			: start.role
				? tf('permissions.copy_name', '{role} copy', { role: roleLabel(start.role.name, t) })
				: ''
	);
	let description = $state(start.mode === 'rename' ? (start.role?.description ?? '') : '');
	let from = $state<'empty' | 'copy'>(copying ? 'copy' : 'empty');
	let copyFrom = $state(untrack(() => start.role?.name ?? roles.find((r) => !r.is_super_admin)?.name ?? ''));
	let error = $state('');
	let busy = $state(false);

	const title = $derived(
		start.mode === 'rename'
			? tf('permissions.rename_title', 'Rename {role}', { role: start.role?.label ?? '' })
			: copying
				? tf('permissions.copy_title', 'Copy {role}', { role: roleLabel(start.role?.name ?? '', t) })
				: tf('permissions.new_role_title', 'New role')
	);
	const copyOptions = $derived(roles.map((r) => ({ value: r.name, label: roleLabel(r.name, t) })));

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		const name = label.trim();
		if (!name) {
			error = tf('common.name_required', 'Name is required');
			return;
		}
		busy = true;
		error = '';
		try {
			const answer =
				start.mode === 'rename' && start.role
					? await updateRole(start.role.name, { label: name, description: description.trim() })
					: await createRole({
							label: name,
							description: description.trim(),
							...(from === 'copy' && copyFrom ? { copyFrom } : { permissions: [] })
						});
			onsaved(answer);
		} catch (err) {
			error =
				err instanceof ApiError
					? roleErrorText({ code: err.code, message: err.message }, t, formatNumber)
					: tf('permissions.save_failed', 'Could not save.');
		} finally {
			busy = false;
		}
	}
</script>

<Dialog {title} {onclose}>
	<form id="role-dialog-form" class="role-form" onsubmit={save} novalidate>
		<Field
			label={tf('permissions.role_name', 'Name')}
			hint={start.mode === 'rename' && start.role
				? tf('permissions.custom_name', 'Name in role maps and the API: {name}', { name: start.role.name })
				: undefined}
			error={error && !label.trim() ? error : undefined}
			required
		>
			{#snippet children(f)}
				<Input {...f} maxlength={ROLE_LABEL_MAX} autocomplete="off" bind:value={label} />
			{/snippet}
		</Field>
		<Field
			label={tf('permissions.role_description', 'Description')}
			hint={tf('permissions.role_description_hint', 'Who gets this role. People shows it.')}
		>
			{#snippet children(f)}
				<Textarea {...f} rows={2} maxlength={ROLE_DESCRIPTION_MAX} bind:value={description} />
			{/snippet}
		</Field>
		{#if start.mode === 'create' && !copying}
			<fieldset class="role-start">
				<legend>{tf('permissions.start_from', 'Start from')}</legend>
				<ChoiceList
					label={tf('permissions.start_from', 'Start from')}
					name="role-start"
					choices={[
						{ value: 'empty', title: tf('permissions.start_empty', 'No permissions') },
						{ value: 'copy', title: tf('permissions.start_copy', 'A copy of a role') }
					]}
					bind:value={from}
				/>
				{#if from === 'copy'}
					<div class="role-copy">
						<Field
							label={tf('permissions.start_copy_role', 'Role to copy')}
							hint={tf(
								'permissions.start_copy_hint',
								'The new role gets the permissions this role has now. Later changes to one role leave the other as it is.'
							)}
						>
							{#snippet children(f)}<Select {...f} options={copyOptions} bind:value={copyFrom} />{/snippet}
						</Field>
					</div>
				{/if}
			</fieldset>
		{:else if copying}
			<p class="role-note">
				{tf(
					'permissions.start_copy_hint',
					'The new role gets the permissions this role has now. Later changes to one role leave the other as it is.'
				)}
			</p>
		{/if}
		{#if error && label.trim()}<p class="text-danger" role="alert">{error}</p>{/if}
	</form>
	{#snippet footer()}
		<Button onclick={onclose}>{tf('common.cancel', 'Cancel')}</Button>
		<Button variant="primary" type="submit" form="role-dialog-form" {busy}>
			{start.mode === 'rename' ? tf('common.save', 'Save') : tf('permissions.create_role', 'Create role')}
		</Button>
	{/snippet}
</Dialog>

<style>
	.role-form {
		display: flex;
		flex-direction: column;
		gap: var(--space-4);
	}
	.role-start {
		margin: 0;
		padding: 0;
		border: 0;
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
	}
	legend {
		padding: 0;
		margin-bottom: var(--space-2);
		font-weight: var(--strong);
	}
	.role-copy {
		padding-inline-start: var(--space-5);
	}
	.role-note {
		margin: 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.role-form :global(.text-danger) {
		margin: 0;
	}
</style>
