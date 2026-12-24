<!--
  Calls a phone number from the signed-in person's extension at NeoPBX
  (docs/neopbx.md): their phone rings first. It is there only when the
  link is on for the person and the number is one NeoPBX can call.
-->
<script lang="ts">
	import { callThroughNeoPBX, neoPBXMe } from '#lib/api/neopbx.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { callable } from './call.ts';

	let { number }: { number: string } = $props();

	let on = $state(false);
	let busy = $state(false);
	const possible = $derived(callable(number));

	$effect(() => {
		if (!possible) return;
		const ctrl = new AbortController();
		neoPBXMe(ctrl.signal).then(
			(me) => {
				if (!ctrl.signal.aborted) on = me.enabled && !!me.extension;
			},
			() => {}
		);
		return () => ctrl.abort();
	});

	async function call() {
		busy = true;
		try {
			await callThroughNeoPBX(number);
			toast.success(t('neopbx.call_started', { number }));
		} catch (err) {
			toast.error(err instanceof Error ? err.message : t('errors.server_error'));
		} finally {
			busy = false;
		}
	}
</script>

{#if on && possible}
	<Button size="sm" {busy} aria-label={t('neopbx.call_number', { number })} onclick={() => void call()}
		>{t('neopbx.call')}</Button
	>
{/if}
