<!--
  A device two computers answer as: both chips side by side, the one seen
  first in front, each with when it was first seen, when it last answered and
  from which address. Neither is preselected; onchoose gets the chip the
  administrator says is the real one, and the other.
-->
<script lang="ts">
	import type { AttestationRecord } from '#lib/api/attestation.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import type { ReportedChip } from '#lib/rules/attestation.ts';
	import Button from '#lib/ui/Button.svelte';
	import Time from '#lib/ui/Time.svelte';
	import ValueCopy from '#lib/ui/ValueCopy.svelte';

	interface Props {
		record: AttestationRecord;
		chips: [ReportedChip, ReportedChip];
		onchoose: (real: ReportedChip, other: ReportedChip) => void;
	}

	let { record, chips, onchoose }: Props = $props();
	const id = $props.id();
	const pairs = $derived([
		[chips[0], chips[1]],
		[chips[1], chips[0]]
	] as const);
</script>

<section class="two" aria-labelledby="{id}-title">
	<h3 id="{id}-title">
		{t('attestation.two_title', {
			device: record.hostname ? `${record.hostname} (${record.device_id})` : record.device_id
		})}
	</h3>
	<p>{t('attestation.two_advice')}</p>
	<div class="chips">
		{#each pairs as [chip, other] (chip.hash)}
			<div>
				<dl class="facts">
					<dt>{t('attestation.col_fingerprint')}</dt>
					<dd><ValueCopy value={chip.hash} label={t('attestation.col_fingerprint')} /></dd>
					<dt>{t('attestation.first_seen')}</dt>
					<dd>
						<Time value={chip.firstSeen} relative={false} />{#if chip.seenFirst}<strong
								>{t('attestation.seen_first')}</strong
							>{/if}
					</dd>
					<dt>{t('attestation.last_answered')}</dt>
					<dd><Time value={chip.lastAnswered} relative={false} /></dd>
					<dt>{t('attestation.last_address')}</dt>
					<dd><ValueCopy value={chip.lastAddress} label={t('attestation.last_address')} /></dd>
				</dl>
				<Button
					flush
					aria-label={t('attestation.choose_real_chip', { chip: chip.hash })}
					onclick={() => onchoose(chip, other)}>{t('attestation.choose_real')}</Button
				>
			</div>
		{/each}
	</div>
</section>

<style>
	.two {
		margin-block: var(--space-6);
	}
	.chips {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 320px), 1fr));
		gap: var(--space-6);
		margin-top: var(--space-4);
	}
	.chips :global(.facts) {
		margin-bottom: var(--space-3);
	}
</style>
