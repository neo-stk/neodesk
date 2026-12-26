<!--
  Needs attention: one line for each thing that waits for someone, only
  while its count is above zero (server problems, accounts without an email
  address for single sign-on, join requests, help requests, banned devices),
  each linking to where it is handled.
-->
<script lang="ts">
	import { formatBytes, formatNumber } from '#lib/i18n/format.ts';
	import { pluralKey, t } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import { allNavPages } from '#lib/shell/nav-pages.ts';
	import { can, session } from '#lib/state/session.svelte.ts';
	import ListRow from '#lib/ui/ListRow.svelte';
	import RowList from '#lib/ui/RowList.svelte';
	import { deviceParts } from '#lib/devices-area/dashboard.ts';
	import type { WidgetProps } from './types.ts';

	let { widget, data }: WidgetProps = $props();
	const uid = $props.id();

	const canDevices = can('device.view');
	const navPages = allNavPages(session.nav);
	const showServerLink = navPages.has('server-management:overview');

	interface HealthRow {
		id: string;
		mark: 'danger' | 'warning';
		title: string;
		href: string;
	}

	const applianceRows = $derived.by<HealthRow[]>(() => {
		const ah = data.status?.appliance_health;
		if (!ah) return [];
		const out: HealthRow[] = [];
		const updatesHref = link('/server/updates');
		if (ah.disk?.status === 'critical') {
			out.push({
				id: 'appliance-disk-critical',
				mark: 'danger',
				title: t('dashboard.appliance_disk_critical', { free: formatBytes(ah.disk.free_bytes) }),
				href: updatesHref
			});
		} else if (ah.disk?.status === 'low') {
			out.push({
				id: 'appliance-disk-low',
				mark: 'warning',
				title: t('dashboard.appliance_disk_low', { free: formatBytes(ah.disk.free_bytes) }),
				href: updatesHref
			});
		}
		if (ah.update?.status === 'rolled_back') {
			out.push({
				id: 'appliance-update-rolled-back',
				mark: 'danger',
				title: t('dashboard.appliance_update_rolled_back'),
				href: updatesHref
			});
		} else if (ah.update?.status === 'failed') {
			out.push({
				id: 'appliance-update-failed',
				mark: 'danger',
				title: t('dashboard.appliance_update_failed'),
				href: updatesHref
			});
		}
		if (ah.os_updates?.status === 'reboot_required') {
			out.push({
				id: 'appliance-os-reboot',
				mark: 'warning',
				title: t('dashboard.appliance_os_reboot'),
				href: updatesHref
			});
		} else if (ah.os_updates?.status === 'overdue') {
			out.push({
				id: 'appliance-os-overdue',
				mark: 'danger',
				title: t('dashboard.appliance_os_overdue', { count: ah.os_updates.security_updates }),
				href: updatesHref
			});
		} else if (ah.os_updates?.status === 'waiting') {
			out.push({
				id: 'appliance-os-waiting',
				mark: 'warning',
				title: t('dashboard.appliance_os_waiting', { count: ah.os_updates.security_updates }),
				href: updatesHref
			});
		}
		if (ah.ssh?.enabled) {
			out.push({
				id: 'appliance-ssh-on',
				mark: 'warning',
				title: t('dashboard.appliance_ssh_on'),
				href: updatesHref
			});
		}
		if (ah.tls?.status === 'expired') {
			out.push({
				id: 'appliance-tls-expired',
				mark: 'danger',
				title: t('dashboard.appliance_tls_expired'),
				href: link('/settings')
			});
		} else if (ah.tls?.status === 'expiring' && ah.tls.days_remaining != null) {
			out.push({
				id: 'appliance-tls-expiring',
				mark: 'warning',
				title: t('dashboard.appliance_tls_expiring', { days: ah.tls.days_remaining }),
				href: link('/settings')
			});
		} else if (ah.tls?.status === 'self_signed') {
			out.push({
				id: 'appliance-tls-self-signed',
				mark: 'warning',
				title: t('dashboard.appliance_tls_self_signed'),
				href: link('/settings')
			});
		}
		return out;
	});

	const keyFileProblem = $derived(data.status?.key_file_problem);
	const signOnWaiting = $derived(data.status?.signon_accounts_waiting_count ?? 0);
	/* The form that only lists what it would enter: a person's address can be another one */
	const signOnCommand = 'neodesk-server signon-address --domain DOMAIN --dry-run'.split(' ');
	const banned = $derived(canDevices && data.stats ? deviceParts(data.stats).banned : 0);
	const rows = $derived(
		(data.problem ? 1 : 0) +
			(data.registrations > 0 ? 1 : 0) +
			(data.openHelp > 0 ? 1 : 0) +
			(banned > 0 ? 1 : 0) +
			(keyFileProblem ? 1 : 0) +
			(signOnWaiting > 0 ? 1 : 0) +
			applianceRows.length
	);
</script>

{#snippet signOnHow()}
	{@const [before = '', after = ''] = t('dashboard.signon_address_how').split('{command}')}
	{before}<span dir="ltr"
		>{#each signOnCommand as word, i (i)}{i ? ' ' : ''}<span class="word">{word}</span>{/each}</span
	>{after}
{/snippet}

<section class="section" aria-labelledby="{uid}-title">
	<div class="section-head">
		<h2 id="{uid}-title">{widget.title || t('dashboard.attention_panel')}</h2>
	</div>
	<div aria-live="polite">
		<RowList>
			{#if data.problem}
				<ListRow
					mark="danger"
					title={t('dashboard.server_status')}
					sub={t(data.problem)}
					href={showServerLink ? link('/server-management?tab=overview') : undefined}
				/>
			{/if}
			{#if keyFileProblem}
				<ListRow
					mark="danger"
					title={keyFileProblem === 'differs'
						? t('dashboard.key_file_differs')
						: t('dashboard.key_file_unreadable')}
				/>
			{/if}
			{#if signOnWaiting > 0}
				<ListRow
					mark="warning"
					title={t(
						pluralKey('dashboard.signon_address_one', 'dashboard.signon_address_many', signOnWaiting),
						{ count: formatNumber(signOnWaiting) }
					)}
					sub={signOnHow}
					href={link('/users?method=oidc')}
				/>
			{/if}
			{#each applianceRows as item (item.id)}
				<ListRow mark={item.mark} title={item.title} href={item.href} />
			{/each}
			{#if data.registrations > 0}
				<ListRow
					mark="warning"
					count={data.registrations}
					title={t('nav.registrations')}
					href={link('/registrations')}
				/>
			{/if}
			{#if data.openHelp > 0}
				<ListRow
					mark="warning"
					count={data.openHelp}
					title={t('nav.help_requests')}
					href={link('/help-requests')}
				/>
			{/if}
			{#if banned > 0}
				<ListRow
					mark="danger"
					count={banned}
					title={t('dashboard.banned')}
					href={link('/devices?status=banned')}
				/>
			{/if}
			{#if !rows}
				<ListRow
					empty
					title={data.attentionKnown && data.statusKnown
						? t('dashboard.attention_none')
						: t('status.checking')}
				/>
			{/if}
		</RowList>
	</div>
</section>

<style>
	/* The command doesn't break at its hyphens */
	.word {
		white-space: nowrap;
	}
</style>
