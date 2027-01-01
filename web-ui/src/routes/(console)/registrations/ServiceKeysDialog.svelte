<!--
  The computers whose background service waits for approval, to approve several
  at once. What is shown is what is approved; a key somebody has to look at
  first says why and isn't ticked.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { approveServiceKeys, type WaitingServiceKey } from '#lib/api/service-keys.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Table from '#lib/ui/Table.svelte';
	import { FormError, createForm } from '#lib/ui/form.svelte.ts';
	import { doubts, pickedAtFirst } from '#lib/devices/service-key.ts';
	import type { Column } from '#lib/ui/table.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import { failure } from './labels.ts';

	let { keys, onclose, ondone }: { keys: WaitingServiceKey[]; onclose: () => void; ondone: () => void } =
		$props();

	let picked = $state.raw(untrack(() => pickedAtFirst(keys)));

	const form = createForm({
		initial: {},
		submit: async () => {
			let left: string[];
			try {
				left = await approveServiceKeys(keys.filter((k) => picked.has(k.device_id)));
			} catch (err) {
				throw failure(err, 'registrations.approve_failed');
			}
			ondone();
			if (left.length) throw new FormError(t('service_key.not_approved'));
			onclose();
		}
	});

	/* One cell for all of it: the key has to be readable whole, also on a phone */
	const columns: Column<WaitingServiceKey>[] = [
		{ id: 'device', label: t('registrations.col_device'), cell: deviceCell }
	];
</script>

{#snippet deviceCell(k: WaitingServiceKey)}{k.name || k.device_id}<span class="cell-sub"
		>{[k.device_id, k.model, k.system, k.ip].filter(Boolean).join(', ')}</span
	><span class="cell-sub">{t('toolkit.serial')}: {k.serial}</span><span class="cell-sub"
		>{t('customfields.key')}: <span class="mono">{k.fingerprint}</span></span
	>{#each doubts(k) as doubt (doubt)}<span class="cell-sub warn">{t(doubt)}</span>{/each}{/snippet}

<Dialog title={t('service_key.title')} class="service-keys-dialog" {onclose}>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		<p class="lead">{t('service_key.waits')}</p>
		<Table
			rows={keys}
			{columns}
			key={(k) => k.device_id}
			label={t('service_key.title')}
			selectable
			bind:selection={picked}
		/>
		<FormStatus status={form.status} />
	</form>
	{#snippet footer()}
		<Button onclick={onclose}>{t('actions.cancel')}</Button>
		<Button
			variant="primary"
			icon={ICONS.approve}
			type="submit"
			form={form.id}
			busy={form.busy}
			disabled={!picked.size}>{t('registrations.approve_btn')}</Button
		>
	{/snippet}
</Dialog>

<style>
	.lead {
		margin: 0 0 var(--space-4);
		max-width: var(--measure);
	}
</style>
