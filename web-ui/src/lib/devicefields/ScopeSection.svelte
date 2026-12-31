<!--
  The fields of one scope: the server's or one organization's under
  Settings › Device fields, or the organization's on its own page. Each field in its order with its name, key, type and
  rules; Move up and Move down save the order at once, Change opens the
  editor (FieldSheet), Delete asks first and names how many devices have a
  value of the field (GET /api/device-fields/{id} counts them). A scope
  holds at most limits.fields fields; Add is off at the limit and says so.

  A list of records, not settings: the settings search skips its rows
  (data-search-skip) and jumps to the section and its Add button.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import {
		deleteField,
		getField,
		reorderFields,
		type FieldDef,
		type FieldList
	} from '#lib/api/deviceFields.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t, tf, tn } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import IconButton from '#lib/ui/IconButton.svelte';
	import SettingsGroup from '#lib/ui/settings/SettingsGroup.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import FieldSheet from './FieldSheet.svelte';
	import { takenKeys } from './model.ts';
	import { fieldLabel, typeName } from './words.ts';
	import { errorText } from '#lib/util/error-text.ts';
	import { moved } from '#lib/util/lists.ts';

	interface Props {
		/** The section's element id (the settings search jumps to it) */
		id: string;
		/** '' for the server's fields */
		orgId: string;
		title: string;
		/** The scope's name in the editor's title, when the section's title is another */
		scopeName?: string;
		description: string;
		list: FieldList;
		keeperNames?: Record<string, string>;
		onchange: (list: FieldList) => void;
		/** Reload the whole list (after a change of one field) */
		onreload: () => Promise<void>;
		/** Buttons beside Add (the tag conversion on the server's section) */
		more?: Snippet;
	}

	let {
		id,
		orgId,
		title,
		scopeName = title,
		description,
		list,
		keeperNames = {},
		onchange,
		onreload,
		more
	}: Props = $props();

	const fields = $derived(list.fields.filter((f) => f.org_id === orgId));
	const full = $derived(fields.length >= list.limits.fields);
	const errText = (err: unknown) => errorText(err, t('errors.server_error'));

	/** The editor: a field to change, or null for a new one */
	let editing = $state<{ field: FieldDef | null } | null>(null);
	let busy = $state('');

	async function move(i: number, delta: number) {
		if (busy) return;
		busy = `move:${i}`;
		const ids = moved(
			fields.map((f) => f.id),
			i,
			delta
		);
		try {
			onchange(await reorderFields(orgId, ids));
			// The focus follows the field to its new place
			queueMicrotask(() => {
				const btn = document.querySelector<HTMLButtonElement>(
					`#${id} [data-field-row="${i + delta}"] .${delta < 0 ? 'field-up' : 'field-down'}`
				);
				(btn && !btn.disabled
					? btn
					: document.querySelector<HTMLElement>(`#${id} [data-field-row="${i + delta}"] .field-edit`)
				)?.focus();
			});
		} catch (err) {
			toast.error(errText(err));
		} finally {
			busy = '';
		}
	}

	async function remove(f: FieldDef) {
		if (busy || f.kept_by) return;
		busy = `delete:${f.id}`;
		let count: number;
		try {
			count = (await getField(f.id)).value_count ?? 0;
		} catch (err) {
			busy = '';
			toast.error(errText(err));
			return;
		}
		busy = '';
		const ok = await confirm({
			title: tf('customfields.delete_title', 'Delete field {name}?', { name: fieldLabel(f) }),
			message: count
				? tn('customfields.delete_message_one', 'customfields.delete_message_many', count)
				: tf('customfields.delete_message_none', 'No device has a value of this field yet.'),
			confirmLabel: tf('customfields.delete', 'Delete field'),
			confirmIcon: ICONS.delete,
			danger: true
		});
		if (!ok) return;
		busy = `delete:${f.id}`;
		try {
			await deleteField(f.id, true);
			toast.success(tf('customfields.deleted', 'Field {name} deleted.', { name: fieldLabel(f) }));
			await onreload();
		} catch (err) {
			toast.error(errText(err));
		} finally {
			busy = '';
		}
	}

	async function saved(f: FieldDef, created: boolean) {
		editing = null;
		toast.success(
			created
				? tf('customfields.added', 'Field {name} added.', { name: fieldLabel(f) })
				: tf('customfields.saved', 'Field {name} saved.', { name: fieldLabel(f) })
		);
		await onreload();
	}
</script>

<SettingsGroup {id} {title} {description}>
	{#snippet actions()}
		<Button
			size="sm"
			icon={ICONS.add}
			id="{id}-add"
			disabled={full}
			onclick={() => (editing = { field: null })}>{tf('customfields.add', 'Add field')}</Button
		>
		{@render more?.()}
	{/snippet}
	<div class="group-body" data-search-skip>
		{#if fields.length}
			<ol class="field-rows">
				{#each fields as f, i (f.id)}
					<li class="field-row" data-field-row={i}>
						<div class="field-text">
							<span class="field-name">{fieldLabel(f)}</span>
							<span class="field-sub"
								><code class="field-key">{f.key}</code><span class="field-type"
									>{f.type === 'choice' && f.multiple
										? tf('customfields.type_choice_multiple', 'Choice, several values')
										: typeName(f.type)}</span
								></span
							>
							{#if f.kept_by}
								{@const keeper = keeperNames[f.kept_by]}
								<span class="field-sub"
									>{keeper
										? t('wazuh_agents.kept_by_name', { name: keeper })
										: t(
												f.kept_by.startsWith('wazuh:')
													? 'wazuh_agents.kept_by_wazuh'
													: 'wazuh_agents.kept_by_integration'
											)}</span
								>
							{/if}
							{#if f.required || f.restricted || f.personal}
								<span class="field-flags">
									{#if f.required}<span class="flag">{tf('customfields.required', 'Required')}</span>{/if}
									{#if f.restricted}<span class="flag">{tf('customfields.restricted', 'Restricted')}</span
										>{/if}
									{#if f.personal}<span class="flag">{tf('customfields.personal', 'Personal data')}</span
										>{/if}
								</span>
							{/if}
						</div>
						<div class="field-actions">
							<IconButton
								class="field-up"
								icon="expand_less"
								label={tf('customfields.move_up', 'Move up: {name}', { name: fieldLabel(f) })}
								disabled={i === 0 || !!busy}
								onclick={() => void move(i, -1)}
							/>
							<IconButton
								class="field-down"
								icon="expand_more"
								label={tf('customfields.move_down', 'Move down: {name}', { name: fieldLabel(f) })}
								disabled={i === fields.length - 1 || !!busy}
								onclick={() => void move(i, 1)}
							/>
							{#if !f.kept_by}
								<IconButton
									class="field-edit"
									icon={ICONS.edit}
									label={tf('customfields.change', 'Change: {name}', { name: fieldLabel(f) })}
									onclick={() => (editing = { field: f })}
								/>
								<IconButton
									class="field-delete"
									icon={ICONS.delete}
									label={tf('customfields.delete_named', 'Delete: {name}', { name: fieldLabel(f) })}
									disabled={!!busy}
									onclick={() => void remove(f)}
								/>
							{/if}
						</div>
					</li>
				{/each}
			</ol>
		{:else}
			<p class="state">
				{tf(
					'customfields.none',
					'No fields yet. Add one for what you keep about devices, such as the customer, the contract or the warranty date.'
				)}
			</p>
		{/if}
		<p class="limit-line" class:is-full={full}>
			{full
				? tf('customfields.limit_full', '{count} of {max} fields: remove one to add another.', {
						count: formatNumber(fields.length),
						max: formatNumber(list.limits.fields)
					})
				: tf('customfields.limit', '{count} of at most {max} fields.', {
						count: formatNumber(fields.length),
						max: formatNumber(list.limits.fields)
					})}
		</p>
	</div>
</SettingsGroup>

{#if editing}
	<FieldSheet
		field={editing.field}
		{orgId}
		{scopeName}
		canOpen={list.seesRestricted}
		limits={list.limits}
		taken={takenKeys(list.fields, orgId)}
		onclose={() => (editing = null)}
		onsaved={saved}
	/>
{/if}

<style>
	.group-body {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
		padding: var(--space-3) var(--row-pad-x);
		min-width: 0;
	}
	.field-rows {
		display: flex;
		flex-direction: column;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.field-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-2) var(--space-4);
		padding: var(--space-2) 0;
		border-top: 1px solid var(--border);
	}
	.field-row:first-child {
		border-top: 0;
	}
	.field-text {
		display: flex;
		flex-direction: column;
		gap: 2px;
		min-width: 0;
	}
	.field-name {
		font-weight: var(--strong);
		overflow-wrap: anywhere;
	}
	.field-sub {
		display: flex;
		flex-wrap: wrap;
		gap: 0 var(--space-3);
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.field-key {
		font-family: var(--mono);
	}
	.field-flags {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-1);
	}
	.flag {
		padding: 0 var(--space-2);
		border: 1px solid var(--border);
		border-radius: var(--radius);
		color: var(--text-muted);
		font-size: var(--text-sm);
		line-height: 1.5;
	}
	.field-actions {
		display: flex;
		gap: var(--space-1);
	}
	.state,
	.limit-line {
		margin: 0;
		color: var(--text-muted);
	}
	.limit-line {
		font-size: var(--text-sm);
	}
	.limit-line.is-full {
		color: var(--warning-text, var(--text));
	}
</style>
