<!--
  The Macs whose background service waits for approval, to approve several
  at once. Every one is ticked; what is shown is what is approved.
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
	import type { Column } from '#lib/ui/table.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import { failure } from './labels.ts';

	let { keys, onclose, ondone }: { keys: WaitingServiceKey[]; onclose: () => void; ondone: () => void } =
		$props();

	let picked = $state.raw(untrack(() => new Set(keys.map((k) => k.device_id))));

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

	const columns: Column<WaitingServiceKey>[] = [
		{ id: 'device', label: t('registrations.col_device'), cell: deviceCell },
		{ id: 'serial', label: t('service_key.serial'), cell: serialCell },
		{ id: 'ip', label: t('devices.ip_address'), cell: ipCell },
		{ id: 'key', label: t('service_key.key'), cell: keyCell }
	];
</script>

{#snippet deviceCell(k: WaitingServiceKey)}{k.name || k.device_id}<span class="cell-sub"
		>{[k.device_id, k.model, k.system].filter(Boolean).join(', ')}</span
	>{#if k.changed}<span class="cell-sub">{t('service_key.changed')}</span>{/if}{/snippet}
{#snippet serialCell(k: WaitingServiceKey)}{k.serial}{/snippet}
{#snippet ipCell(k: WaitingServiceKey)}{k.ip}{/snippet}
{#snippet keyCell(k: WaitingServiceKey)}<span class="mono">{k.fingerprint}</span>{/snippet}

<Dialog title={t('service_key.waits_title')} class="service-keys-dialog" {onclose}>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		<p>{t('service_key.waits')}</p>
		<Table
			rows={keys}
			{columns}
			key={(k) => k.device_id}
			label={t('service_key.waits_title')}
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
