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
	import { allowService, refuseService, withdrawService } from '../actions.svelte.ts';
	import type { DeviceLike } from '../model.ts';
	import PanelSection from './PanelSection.svelte';
	import { serviceFacts } from '../service-key.ts';

	let { device, serviceKey }: { device: DeviceLike; serviceKey: DeviceServiceKey } = $props();

	const request = $derived(serviceKey.request);
	const approved = $derived(serviceKey.approved);
	const mayDecide = $derived(can('enrollment.approve'));
	const labels = $derived({
		serial: t('service_key.serial'),
		address: t('devices.ip_address'),
		key: t('service_key.key')
	});
</script>

{#if request && !request.refused}
	<Notice tone="warning" title={t('service_key.waits_title')} role="note">
		<p>{t('service_key.waits')}</p>
		{#if request.changed}<p>{t('service_key.changed')}</p>{/if}
		<Facts items={serviceFacts(request, labels)} />
		{#if mayDecide}
			<div class="dp-buttons">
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
		{#if approved}
			<p>
				{t('service_key.approved', {
					user: approved.approved_by,
					date: formatDateTime(approved.approved_at)
				})}
			</p>
			{#if mayDecide}
				<Button size="sm" onclick={() => void withdrawService(device, approved)}
					>{t('service_key.withdraw')}</Button
				>
			{/if}
		{:else if request}
			<p>{t('service_key.refused')}</p>
			<Facts items={serviceFacts(request, labels)} />
			{#if mayDecide}
				<Button size="sm" onclick={() => void allowService(device, request)}
					>{t('registrations.approve_btn')}</Button
				>
			{/if}
		{/if}
	</PanelSection>
{/if}

<style>
	.dp-buttons {
		display: flex;
		gap: var(--space-2);
		margin-top: var(--space-3);
	}
</style>
