<!--
  A new key that waits for approval: which computer brought it, from where
  and when, and its fingerprint to compare. A key that came before it is
  named too, so nobody approves the wrong one of two.
-->
<script lang="ts">
	import type { KeyRequest } from '#lib/api/key-request.ts';
	import { formatDateTime } from '#lib/i18n/format.ts';
	import { tf } from '#lib/i18n/i18n.svelte.ts';

	let { id, request }: { id: string; request: KeyRequest } = $props();
</script>

<p>
	{tf(
		'device_detail.key_request_line',
		'{hostname} tried to rejoin from {ip} on {date} with a new key ({fingerprint}). A reinstall or a reset makes a new key.',
		{
			hostname: request.hostname || id,
			ip: request.ip ?? '',
			date: request.requested_at ? formatDateTime(request.requested_at) : '',
			fingerprint: request.fingerprint ?? ''
		}
	)}
</p>
{#if request.earlier_ip}
	<p>
		{tf(
			'device_detail.key_request_earlier',
			"Another key came before this one, from {ip} on {date}. Approve only if you know which one is the computer's.",
			{
				ip: request.earlier_ip,
				date: request.earlier_at ? formatDateTime(request.earlier_at) : ''
			}
		)}
	</p>
{/if}
