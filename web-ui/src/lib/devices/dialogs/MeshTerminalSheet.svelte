<!--
  A shell on a MeshAgent device, in a wide side sheet. Escape goes to the
  shell; Shift+Escape closes the sheet (the Terminal component says so
  under the box). Closing the sheet ends the connection.
-->
<script lang="ts">
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import Terminal from '#lib/remote/terminal/Terminal.svelte';
	import { meshAdapter, meshTerminalUrl, socketConnect } from '#lib/remote/terminal/terminal.ts';
	import { recordedConnect } from '#lib/remote/recording/connect.ts';
	import type { DeviceLike } from '../model.ts';

	let { device, settle }: { device: DeviceLike; settle: (done: true | null) => void } = $props();

	// Recorded as text when the device's rule says always (recording/connect.ts)
	const connect = recordedConnect(
		socketConnect(() => meshTerminalUrl(device.id), meshAdapter()),
		() => ({
			kind: 'terminal',
			deviceId: device.id,
			sessionId: ''
		})
	);
</script>

<Sheet
	wide
	title={tf('mesh.terminal_title_named', 'Remote terminal on {id}', { id: device.id })}
	subtitle={t('mesh.terminal_sheet_desc')}
	onclose={() => settle(true)}
>
	<div class="mesh-term">
		<Terminal label={t('mesh.terminal_title')} {connect} focusOnOpen />
	</div>
	{#snippet footer()}
		<Button onclick={() => settle(true)}>{t('actions.close')}</Button>
	{/snippet}
</Sheet>

<style>
	/* The terminal takes the height the sheet has */
	.mesh-term {
		display: flex;
		flex-direction: column;
		height: 100%;
		min-height: 320px;
	}
	.mesh-term > :global(.terminal) {
		flex: 1;
	}
</style>
