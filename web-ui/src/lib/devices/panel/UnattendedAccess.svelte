<!--
  Unattended access (Overview, NeoDesk Companion and NeoDesk Desktop): one
  sentence. For Desktop, whether it takes its permanent password, from the
  server's decision (unattended_access). For the Companion, what it does with staff who connect without someone at the computer
  clicking Allow, from the organizations' connection mode and allowed
  operators and the device's access policy, with the
  same precedence as the server's check (lib/devices/unattended.ts).
  Nothing shows while the mode can't be read (an organization whose
  policies this account doesn't see). A Companion that waits for an
  administrator's yes on the computer says that instead. Change opens the access policy sheet.
-->
<script lang="ts">
	import { getAccessPolicy } from '#lib/api/devices.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import { editAccessPolicy, may } from '../actions.svelte.ts';
	import type { PanelDevice } from '../panel-logic.ts';
	import { accessFromAnswer, companionSentence, desktopLine, isDesktopDevice } from '../unattended.ts';
	import PanelSection from './PanelSection.svelte';

	let { device }: { device: PanelDevice } = $props();

	let sentence = $state('');
	let reload = $state(0);

	$effect(() => {
		const id = device.id;
		void reload;
		const ctrl = new AbortController();
		sentence = '';
		(async () => {
			const policy = await getAccessPolicy(id, ctrl.signal);
			if (policy.waits_for_administrator) {
				if (!ctrl.signal.aborted) sentence = t('devices.waits_for_administrator');
				return;
			}
			// NeoDesk Desktop: the server's decision itself
			if (isDesktopDevice(device)) {
				if (!ctrl.signal.aborted) sentence = desktopLine(policy.unattended_access, t) ?? '';
				return;
			}
			// The organizations' rule decides first; without it the sentence
			// could be wrong, so none shows
			if (policy.org_id && typeof policy.org_mode !== 'string') return;
			if (!ctrl.signal.aborted)
				sentence = companionSentence(
					policy.org_mode || null,
					policy.org_operators ?? [],
					accessFromAnswer(policy),
					t
				);
		})().catch(() => {
			if (!ctrl.signal.aborted) sentence = '';
		});
		return () => ctrl.abort();
	});

	async function change() {
		if (await editAccessPolicy(device)) reload++;
	}
</script>

{#if sentence}
	<PanelSection title={t('devices.unattended_access')}>
		{#snippet actions()}
			{#if may.accessPolicy(device)}
				<Button size="sm" onclick={change}>{t('devices.access_policy_change')}</Button>
			{/if}
		{/snippet}
		<p class="dp-unattended" data-testid="unattended-sentence">{sentence}</p>
	</PanelSection>
{/if}

<style>
	.dp-unattended {
		margin: 0;
	}
</style>
