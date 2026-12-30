<!--
  Plays a terminal recording (asciicast v2, recording/terminal.ts) in a
  terminal that is dark in both themes, with play and pause, a slider to
  seek, the time and the speed. Seeking redraws the terminal from the
  start up to that moment, so it lands on exactly what was on screen.
  What the person typed ("i" events) is not drawn: the terminal shows its
  echo already.
-->
<script lang="ts">
	import { formatClock } from '#lib/i18n/format.ts';
	import { onMount } from 'svelte';
	import type { Terminal as XTerm } from '@xterm/xterm';
	import { tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Select from '#lib/ui/Select.svelte';
	import { refusalText } from '#lib/api/recordings.ts';
	import { parseCast, type Cast, type CastEvent } from '#lib/remote/recording/terminal.ts';

	let { src, label }: { src: string; label: string } = $props();

	let host = $state<HTMLDivElement | null>(null);
	let cast = $state.raw<Cast | null>(null);
	let error = $state('');
	/** The server refused the file; the message is its reason */
	class Refused extends Error {}
	let playing = $state(false);
	let at = $state(0);
	let speed = $state(1);

	let term: XTerm | null = null;
	/** The next event to draw */
	let next = 0;
	let timer: ReturnType<typeof setTimeout> | null = null;
	/** When playback started, in page time, and from which recording time */
	let startedAt = 0;
	let startedFrom = 0;

	function stopTimer() {
		if (timer) clearTimeout(timer);
		timer = null;
	}

	/** Draws everything up to time t from the start */
	function seek(t: number) {
		if (!cast || !term) return;
		next = 0;
		draw(due(t), true);
		at = t;
		if (playing) {
			startedAt = performance.now();
			startedFrom = t;
			schedule();
		}
	}

	/** The events up to time t that are not drawn yet */
	function due(t: number): CastEvent[] {
		const from = next;
		const events = cast?.events ?? [];
		for (let e = events[next]; e && e.t <= t; e = events[next]) next++;
		return events.slice(from, next);
	}

	/** What is drawn now; the next events wait for it */
	let drawing = Promise.resolve();
	/** Counts the redraws from the start: one that a newer one replaced stops */
	let redraws = 0;

	/**
	 * Draws events after the ones before them. xterm takes output in later
	 * but a size at once, so each size waits for the output before it.
	 */
	function draw(events: CastEvent[], fromStart = false) {
		const mine = fromStart ? ++redraws : redraws;
		const write = (out: string) => new Promise<void>((done) => (term ? term.write(out, done) : done()));
		drawing = drawing.then(async () => {
			if (mine !== redraws || !term || !cast) return;
			if (fromStart) {
				term.reset();
				term.resize(cast.width, cast.height);
			}
			let out = '';
			for (const e of events) {
				if (e.code === 'o') out += e.data;
				const size = e.code === 'r' && /^(\d+)x(\d+)$/.exec(e.data);
				if (!size) continue;
				await write(out);
				out = '';
				if (mine !== redraws) return;
				term?.resize(Number(size[1]), Number(size[2]));
			}
			if (out) await write(out);
		});
	}

	function schedule() {
		stopTimer();
		if (!cast || !playing) return;
		const e = cast.events[next];
		if (!e) {
			playing = false;
			at = cast.duration;
			return;
		}
		const now = startedFrom + ((performance.now() - startedAt) / 1000) * speed;
		const wait = Math.max(0, ((e.t - now) * 1000) / speed);
		timer = setTimeout(step, Math.min(wait, 1000));
	}

	function step() {
		if (!cast || !term) return;
		const now = startedFrom + ((performance.now() - startedAt) / 1000) * speed;
		draw(due(now));
		at = Math.min(now, cast.duration);
		schedule();
	}

	function toggle() {
		if (!cast) return;
		if (playing) {
			playing = false;
			stopTimer();
			return;
		}
		if (at >= cast.duration) seek(0);
		playing = true;
		startedAt = performance.now();
		startedFrom = at;
		schedule();
	}

	function setSpeed(v: number) {
		speed = v;
		if (playing) {
			startedAt = performance.now();
			startedFrom = at;
			schedule();
		}
	}

	onMount(() => {
		let disposed = false;
		void (async () => {
			try {
				const [xterm, text] = await Promise.all([
					import('@xterm/xterm'),
					fetch(src, { credentials: 'same-origin' }).then(async (r) => {
						if (!r.ok) throw new Refused(await refusalText(r));
						return r.text();
					}),
					import('@xterm/xterm/css/xterm.css')
				]);
				if (disposed || !host) return;
				const c = parseCast(text);
				term = new xterm.Terminal({
					cols: c.width,
					rows: c.height,
					disableStdin: true,
					cursorBlink: false,
					fontSize: 13,
					scrollback: 5000,
					fontFamily: getComputedStyle(host).fontFamily || 'monospace',
					theme: { background: '#111414', foreground: '#e3e6e6' }
				});
				term.open(host);
				cast = c;
				seek(0);
			} catch (err) {
				if (disposed) return;
				const reason = err instanceof Refused ? err.message : '';
				error = [tf('recordings.cant_play', 'This recording could not be loaded.'), reason]
					.filter(Boolean)
					.join(' ');
			}
		})();
		return () => {
			disposed = true;
			stopTimer();
			term?.dispose();
			term = null;
		};
	});

	const speeds = [
		{ value: 1, label: '1×' },
		{ value: 2, label: '2×' },
		{ value: 4, label: '4×' },
		{ value: 8, label: '8×' }
	];
</script>

<div class="cast-player">
	{#if error}
		<p class="cast-error" role="alert">{error}</p>
	{/if}
	<div class="cast-screen" bind:this={host} role="img" aria-label={label}></div>
	<div class="cast-controls">
		<Button
			size="sm"
			icon={playing ? 'pause' : 'play_arrow'}
			disabled={!cast}
			onclick={toggle}
			aria-label={playing ? tf('recordings.pause', 'Pause') : tf('recordings.play', 'Play')}
			>{playing ? tf('recordings.pause', 'Pause') : tf('recordings.play', 'Play')}</Button
		>
		<input
			class="cast-seek"
			type="range"
			min="0"
			max={cast?.duration ?? 0}
			step="0.1"
			value={at}
			disabled={!cast}
			aria-label={tf('recordings.position', 'Position')}
			aria-valuetext={formatClock(at)}
			oninput={(e) => seek(Number((e.currentTarget as HTMLInputElement).value))}
		/>
		<span class="cast-time mono">{formatClock(at)} / {formatClock(cast?.duration ?? 0)}</span>
		<Select
			small
			width="short"
			aria-label={tf('recordings.speed', 'Speed')}
			options={speeds}
			bind:value={() => speed, (v) => setSpeed(Number(v ?? 1))}
		/>
	</div>
</div>

<style>
	.cast-player {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
		min-width: 0;
	}
	/* xterm measures its cells in this font: the page's own font would spread the text out */
	.cast-screen {
		font-family: var(--mono);
		background: #111414;
		color: #e3e6e6;
		min-height: 320px;
		overflow: auto;
		border-radius: var(--radius);
		padding: var(--space-2);
	}
	.cast-controls {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
	}
	.cast-seek {
		flex: 1;
		min-width: 120px;
	}
	.cast-time {
		font-size: var(--text-sm);
		white-space: nowrap;
	}
	.cast-error {
		color: var(--danger);
	}
</style>
