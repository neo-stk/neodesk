<!--
  A video stream from the device (camera, screen preview): pictures only, no
  input. Connect needs cdap.command, as the video socket checks.
-->
<script lang="ts">
	import { tick } from 'svelte';
	import { tf, t } from '#lib/i18n/i18n.svelte.ts';
	import type { Widget } from '#lib/devices-area/cdap/model.ts';
	import { VideoSession, cdapSocketUrl, type StreamState } from '#lib/devices-area/cdap/streams.ts';
	import { prepareCanvas, type CanvasRecording } from '#lib/remote/recording/canvas.ts';
	import Watermark from '#lib/remote/viewer/Watermark.svelte';
	import { session as account } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import { ICONS } from '#lib/util/icons.ts';

	interface Props {
		widget: Widget;
		deviceId: string;
		deviceName: string;
		canConnect: boolean;
	}

	let { widget, deviceId, deviceName, canConnect }: Props = $props();

	let canvas = $state<HTMLCanvasElement | null>(null);
	let connectBtn = $state<HTMLElement | null>(null);
	let session: VideoSession | null = null;
	/** Counts the presses of Connect and Disconnect, so a cancelled connect stops */
	let attempt = 0;
	/** By the device's rule (recording/canvas.ts) */
	let recording = $state.raw<CanvasRecording | null>(null);
	let phase = $state<StreamState>('idle');
	let message = $state('');

	const open = $derived(phase === 'open');

	async function connect() {
		if (!canvas || session || phase === 'connecting') return;
		const mine = ++attempt;
		phase = 'connecting';
		message = '';
		let rec: CanvasRecording;
		try {
			rec = await prepareCanvas({
				deviceId,
				part: `video:${widget.id}`,
				canvas,
				person: account.user?.display_name || account.user?.username || '',
				onfail(why) {
					if (recording !== rec) return;
					disconnect();
					phase = 'error';
					message = why;
				}
			});
		} catch (err) {
			if (mine !== attempt) return;
			phase = 'error';
			message = err instanceof Error ? err.message : String(err);
			return;
		}
		if (mine !== attempt || !canvas) {
			rec.end();
			return;
		}
		recording = rec;
		const s = new VideoSession(cdapSocketUrl(deviceId, 'video'), widget.id, canvas, (state, msg) => {
			phase = state;
			message = msg ?? '';
			if (state === 'open') void rec.begin();
			if (state === 'closed' || state === 'error') {
				if (session === s) session = null;
				stopRecording(rec);
			}
		});
		session = s;
		s.open();
	}

	function stopRecording(rec = recording) {
		rec?.end();
		if (recording === rec) recording = null;
	}

	function disconnect() {
		attempt++;
		session?.close();
		session = null;
		stopRecording();
		phase = 'closed';
		void tick().then(() => connectBtn?.focus());
	}

	$effect(() => () => {
		attempt++;
		session?.close();
		session = null;
		stopRecording();
	});

	const overlay = $derived(
		phase === 'connecting'
			? tf('cdap.connecting', 'Connecting…')
			: phase === 'error'
				? message || tf('cdap.stream_failed', 'Could not connect.')
				: t('cdap.disconnected')
	);
</script>

<div class="video-widget">
	<div
		class={['vd-stage', open && 'is-open']}
		role={open ? 'img' : undefined}
		aria-label={open ? tf('cdap.video_label', 'Video from {name}', { name: deviceName }) : undefined}
	>
		<canvas bind:this={canvas} class="vd-canvas" width="640" height="480" aria-hidden="true"></canvas>
		{#if open && recording?.watermark}<Watermark info={recording.watermark} />{/if}
		{#if !open}<div class="vd-overlay" aria-live="polite">{overlay}</div>{/if}
	</div>
	{#if canConnect}
		<div class="vd-actions">
			{#if phase === 'open' || phase === 'connecting'}
				<Button size="sm" onclick={disconnect}>{t('remote.disconnect')}</Button>
			{:else}
				<Button bind:element={connectBtn} icon={ICONS.view} onclick={() => void connect()}
					>{t('cdap.connect_video')}</Button
				>
			{/if}
		</div>
	{/if}
</div>

<style>
	.video-widget {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
		min-width: 0;
	}
	/* Until the stream runs, a short stage with the state in words */
	.vd-stage:not(.is-open) {
		aspect-ratio: auto;
		height: 10rem;
	}
	.vd-stage {
		position: relative;
		overflow: hidden;
		border-radius: var(--radius);
		background: #000;
		aspect-ratio: 16 / 9;
	}
	.vd-canvas {
		display: block;
		width: 100%;
		height: 100%;
		object-fit: contain;
	}
	.vd-overlay {
		position: absolute;
		inset: 0;
		display: flex;
		align-items: center;
		justify-content: center;
		padding: var(--space-3);
		background: #000;
		color: #c9cfcf;
		text-align: center;
		overflow-wrap: anywhere;
	}
	.vd-actions {
		display: flex;
		justify-content: center;
		padding: var(--space-2);
	}
</style>
