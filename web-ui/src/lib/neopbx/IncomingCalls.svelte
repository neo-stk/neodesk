<!--
  A notice for each call that rings at the signed-in person's extension at
  NeoPBX (docs/neopbx.md): who calls, the people of this console the
  number belongs to and their computers, each with Connect, which opens the
  remote session. It asks whether the link is on for the person once, and
  then reads the ringing calls every three seconds while the tab is shown.
  A dismissed call stays away; a call that stops ringing goes by itself.
  The notice keeps its place, so nobody misses Connect: messages
  (ToastHost) show above it meanwhile.
-->
<script lang="ts">
	import { neoPBXMe, incomingNeoPBXCalls, type NeoPBXIncomingCall } from '#lib/api/neopbx.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { poll } from '#lib/state/live.ts';
	import Button from '#lib/ui/Button.svelte';
	import IconButton from '#lib/ui/IconButton.svelte';
	import Status from '#lib/ui/Status.svelte';
	import { callerName, visibleCalls } from './incoming.ts';

	let { every = 3000 }: { every?: number } = $props();

	let calls = $state.raw<NeoPBXIncomingCall[]>([]);
	let dismissed = $state.raw<string[]>([]);

	$effect(() => {
		let stop: (() => void) | undefined;
		let gone = false;
		const ctrl = new AbortController();
		neoPBXMe(ctrl.signal).then(
			(me) => {
				if (gone || !me.enabled || !me.extension) return;
				stop = poll(
					async () => {
						calls = await incomingNeoPBXCalls(ctrl.signal);
					},
					{ every, essential: true }
				);
			},
			() => {}
		);
		return () => {
			gone = true;
			ctrl.abort();
			stop?.();
		};
	});

	const shown = $derived(visibleCalls(calls, dismissed));

	/** Tells the messages, which hang off <body> outside this component, how much room the notice takes */
	function makeRoom(node: HTMLElement) {
		const body = document.body;
		const measure = () => body.style.setProperty('--incoming-calls-h', `${node.offsetHeight}px`);
		measure();
		body.dataset.incomingCalls = '';
		const ro = typeof ResizeObserver === 'function' ? new ResizeObserver(measure) : null;
		ro?.observe(node);
		return () => {
			ro?.disconnect();
			delete body.dataset.incomingCalls;
			body.style.removeProperty('--incoming-calls-h');
		};
	}
</script>

{#if shown.length}
	<section class="incoming" {@attach makeRoom} aria-label={t('neopbx.incoming_label')} aria-live="polite">
		{#each shown as call (call.call_id)}
			<div class="call" role="group" aria-label={t('neopbx.incoming_from', { name: callerName(call) })}>
				<div class="head">
					<p class="title">{t('neopbx.incoming_from', { name: callerName(call) })}</p>
					<IconButton
						icon="close"
						label={t('neopbx.dismiss')}
						onclick={() => (dismissed = [...dismissed, call.call_id])}
					/>
				</div>
				{#if callerName(call) !== call.number}<p class="number" dir="ltr">{call.number}</p>{/if}
				{#each call.people as person (person.id)}
					<p class="person"><a href={person.open_url}>{person.name}</a></p>
					{#if person.devices.length}
						<ul class="devices" aria-label={t('neopbx.devices_of', { name: person.name })}>
							{#each person.devices as d (d.id)}
								<li>
									<span class="device">{d.name}</span>
									<Status
										tone={d.online ? 'good' : 'neutral'}
										label={d.online ? t('neopbx.online') : t('neopbx.offline')}
									/>
									<Button size="sm" href={d.connect_url} aria-label={t('neopbx.connect_to', { name: d.name })}
										>{t('neopbx.connect')}</Button
									>
								</li>
							{/each}
						</ul>
					{:else}
						<p class="none">{t('neopbx.no_devices')}</p>
					{/if}
				{/each}
			</div>
		{/each}
	</section>
{/if}

<style>
	.incoming {
		position: fixed;
		inset-block-end: calc(var(--bottom-nav-h, 0px) + var(--space-4));
		inset-inline-end: var(--space-4);
		z-index: 60;
		display: grid;
		gap: var(--space-2);
		width: min(26rem, calc(100vw - 2 * var(--space-4)));
		/* Many computers scroll, so the messages above stay on the screen */
		max-height: 60dvh;
		overflow-y: auto;
	}
	:global(body[data-incoming-calls] > .toast-container[data-layer-live]) {
		bottom: calc(var(--incoming-calls-h) + var(--bottom-nav-h, 0px) + var(--space-4) + var(--space-2));
	}
	.call {
		background: var(--bg-float);
		border: 1px solid var(--border);
		border-radius: var(--radius);
		padding: var(--space-3) var(--space-4);
		display: grid;
		gap: var(--space-2);
	}
	.head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-2);
	}
	.title {
		margin: 0;
		font-weight: 600;
	}
	.number,
	.none {
		margin: 0;
		color: var(--text-muted);
	}
	.person {
		margin: 0;
	}
	.devices {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-1);
	}
	.devices li {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
		min-height: 44px;
	}
	.device {
		flex: 1;
		overflow-wrap: anywhere;
	}
</style>
