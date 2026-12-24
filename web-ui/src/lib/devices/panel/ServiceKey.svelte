<!--
  The key of a Mac's background service: the request that waits, and once
  somebody decided, what they decided.
-->
<script lang="ts">
	import type { DeviceServiceKey } from '#lib/api/service-keys.ts';
	import { formatDateTime } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Facts from '#lib/ui/Facts.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Status from '#lib/ui/Status.svelte';
	import { allowService, refuseService, withdrawService } from '../actions.svelte.ts';
	import type { DeviceLike } from '../model.ts';
	import PanelSection from './PanelSection.svelte';
	import { serviceFacts } from '../service-key.ts';

	let { device, serviceKey }: { device: DeviceLike; serviceKey: DeviceServiceKey } = $props();

	const request = $derived(serviceKey.request);
	const approved = $derived(serviceKey.approved);
	const mayDecide = $derived(can('enrollment.approve'));
	const labels = $derived({
		serial: t('toolkit.serial'),
		address: t('devices.ip_address'),
		key: t('customfields.key')
	});
</script>

{#if request && !request.refused}
	<Notice tone="warning" title={t('service_key.title')} role="note">
		<p>{t('service_key.waits')}</p>
		{#if request.changed}<p>{t('service_key.changed')}</p>{/if}
		<Facts items={serviceFacts(request, labels)} />
		{#if mayDecide}
			<div class="decide">
				<Button size="sm" variant="primary" onclick={() => void allowService(device, request)}
					>{t('registrations.approve_btn')}</Button
				>
				<Button size="sm" onclick={() => void refuseService(device, request)}
					>{t('registrations.reject_btn')}</Button
				>
			</div>
		{/if}
	</Notice>
{/if}

{#if approved || request?.refused}
	<PanelSection title={t('service_key.title')}>
		<div class="decided">
			{#if approved}
				<Status tone="good" label={t('registrations.status_approved')} />
				<span class="dp-muted"
					>{t('registrations.decided_by_on', {
						name: approved.approved_by,
						date: formatDateTime(approved.approved_at)
					})}</span
				>
				{#if mayDecide}
					<Button size="sm" onclick={() => void withdrawService(device, approved)}
						>{t('service_key.withdraw')}</Button
					>
				{/if}
			{:else if request}
				<Status tone="neutral" label={t('registrations.status_rejected')} />
				{#if mayDecide}
					<Button size="sm" onclick={() => void allowService(device, request)}
						>{t('registrations.approve_btn')}</Button
					>
				{/if}
			{/if}
		</div>
		{#if !approved && request}<Facts items={serviceFacts(request, labels)} />{/if}
	</PanelSection>
{/if}

<style>
	.decide,
	.decided {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
	}
	.decide {
		margin-top: var(--space-3);
	}
</style>
