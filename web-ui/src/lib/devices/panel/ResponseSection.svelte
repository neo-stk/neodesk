<!--
  Response: what a person may do to contain a device (docs/device-response.md):
  end its sessions, lock it, message its user, block new sessions, isolate it
  from the network. The block and the isolation show as a state with who set
  them and when; each action asks first and says what it does. The server
  checks every action's permission again, as the signed-in account. While an
  action is open or an isolation unconfirmed, the section reads the state
  again every 15 seconds.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { has, t } from '#lib/i18n/i18n.svelte.ts';
	import { formatDateTime } from '#lib/i18n/format.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import { poll } from '#lib/state/live.ts';
	import { confirm, confirmChecked } from '#lib/ui/dialogs.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import Icon from '#lib/ui/Icon.svelte';
	import Button from '#lib/ui/Button.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Select from '#lib/ui/Select.svelte';
	import States from '#lib/ui/States.svelte';
	import Textarea from '#lib/ui/Textarea.svelte';
	import * as responseApi from '#lib/api/response.ts';
	import type { AllowEntry, ResponseInput, ResponseView } from '#lib/api/response.ts';
	import { deviceLabel } from '../model.ts';
	import type { PanelDevice } from '../panel-logic.ts';
	import PanelSection from './PanelSection.svelte';
	import { byKey, codeKey, needsRefresh, releasedKey } from './response-logic.ts';

	interface Props {
		device: PanelDevice;
	}

	let { device }: Props = $props();

	let view = $state<ResponseView | null>(null);
	let loadError = $state('');
	let busy = $state(false);
	let messageOpen = $state(false);
	let title = $state('');
	let text = $state('');
	let hours = $state(0);

	const REFRESH_MS = 15_000;
	const mayRespond = $derived(can('device.respond'));
	const mayIsolate = $derived(can('device.isolate'));
	const label = $derived(deviceLabel(device));

	/** The server answers a refused read with a code; one without a sentence is not shown */
	function loadFailure(err: unknown): string {
		const key = codeKey(responseApi.refusalOf(err).code);
		if (has(key)) return t(key);
		const message = err instanceof Error ? err.message : '';
		return !message || /^[a-z0-9_]+$/.test(message) ? t('errors.server_error') : message;
	}

	async function load() {
		try {
			view = await responseApi.getResponse(device.id);
			loadError = '';
		} catch (err) {
			// A state read before stays, and the regular requests go on
			loadError = loadFailure(err);
		}
	}

	onMount(load);

	// Read again while the device still has to answer
	const refreshing = $derived(!!view && needsRefresh(view));
	$effect(() => {
		if (!refreshing) return;
		return poll(load, { every: REFRESH_MS, immediate: false });
	});

	/** Who set a part: the account, "found on the device", or another organization */
	function who(by: string): string {
		const key = byKey(by);
		return key ? t(key) : by;
	}

	function when(at: string | null): string {
		return at ? formatDateTime(at) : '';
	}

	function codeText(code: string): string {
		const key = codeKey(code);
		return has(key) ? t(key) : t('device_response.code_other', { code });
	}

	function failed(err: unknown) {
		const { code } = responseApi.refusalOf(err);
		if (code === 'token_permission' || (!code && (err as { status?: number })?.status === 403)) {
			toast.error(t('device_response.error_permission'));
			return;
		}
		toast.error(code ? codeText(code) : t('device_response.error_failed'));
	}

	/** Sends the action; answers null when it went through, else the refusal */
	async function send(input: ResponseInput): Promise<{ code: string; reasons: string[] } | null> {
		busy = true;
		try {
			await responseApi.takeResponse(device.id, input);
			toast.success(t('device_response.sent'));
			messageOpen = false;
			title = '';
			text = '';
			return null;
		} catch (err) {
			const refusal = responseApi.refusalOf(err);
			// A protected host the view didn't name: isolate() asks again
			if (!(refusal.code === 'protected_host' && input.action === 'isolate' && !input.override_protected)) {
				failed(err);
			}
			return refusal;
		} finally {
			busy = false;
			await load();
		}
	}

	async function endSessions() {
		const ok = await confirm({
			title: t('device_response.confirm_end_title', { device: label }),
			message: t('device_response.confirm_end_message'),
			confirmLabel: t('device_response.end_sessions'),
			danger: true
		});
		if (ok) await send({ action: 'end_sessions' });
	}

	async function lock() {
		const ok = await confirm({
			title: t('device_response.confirm_lock_title', { device: label }),
			message: t('device_response.confirm_lock_message'),
			confirmLabel: t('device_response.lock')
		});
		if (ok) await send({ action: 'lock_screen' });
	}

	async function sendMessage() {
		const ok = await confirm({
			title: t('device_response.confirm_message_title', { device: label }),
			message: t('device_response.confirm_message_message'),
			confirmLabel: t('device_response.message')
		});
		if (ok) await send({ action: 'message', title: title.trim(), text: text.trim() });
	}

	async function block() {
		const ok = await confirm({
			title: t('device_response.confirm_block_title', { device: label }),
			message:
				t('device_response.confirm_block_message') +
				(view?.capabilities.block_sessions === 'server_only'
					? '\n\n' + t('device_response.block_server_only')
					: ''),
			confirmLabel: t('device_response.block'),
			danger: true
		});
		if (ok) await send({ action: 'block_sessions' });
	}

	async function allow() {
		const ok = await confirm({
			title: t('device_response.confirm_allow_title', { device: label }),
			message: t('device_response.confirm_allow_message'),
			confirmLabel: t('device_response.allow')
		});
		if (ok) await send({ action: 'allow_sessions' });
	}

	function entryText(e: AllowEntry): string {
		const key = 'device_response.role_' + e.role;
		const role = has(key) ? t(key) : e.role;
		return role + ': ' + e.host + ' (' + e.ports.map((p) => p.port + '/' + p.proto).join(', ') + ')';
	}

	/** Asks with the allow list, and with the override box for a protected host */
	async function askIsolate(reasons: string[]): Promise<boolean> {
		if (!view) return false;
		const answer = await confirmChecked({
			title: t('device_response.confirm_isolate_title', { device: label }),
			message: t('device_response.confirm_isolate_message'),
			items: view.allow.map(entryText),
			after: t('device_response.confirm_isolate_after', { minutes: view.rollback_minutes }),
			confirmLabel: t('device_response.isolate'),
			danger: true,
			check: reasons.length
				? {
						label: t('device_response.confirm_isolate_override', {
							reasons: reasons.map((r) => t('device_response.reason_' + r)).join(', ')
						}),
						hint: t('device_response.confirm_isolate_override_hint'),
						required: true
					}
				: undefined
		});
		return answer.confirmed && (!reasons.length || answer.checked);
	}

	async function isolate() {
		if (!view || !view.allow.length) return;
		const known = view.protected;
		if (!(await askIsolate(known))) return;
		const duration = hours ? hours * 60 : undefined;
		const refused = await send({
			action: 'isolate',
			duration_minutes: duration,
			override_protected: known.length ? true : undefined
		});
		// The server found a protected host the view didn't name: ask again with its reasons
		if (refused?.code === 'protected_host' && !known.length) {
			const reasons = refused.reasons.length ? refused.reasons : ['neodesk_server'];
			if (await askIsolate(reasons)) {
				await send({ action: 'isolate', duration_minutes: duration, override_protected: true });
			}
		}
	}

	async function release() {
		const ok = await confirm({
			title: t('device_response.confirm_release_title', { device: label }),
			message: t('device_response.confirm_release_message'),
			confirmLabel: t('device_response.release')
		});
		if (ok) await send({ action: 'release' });
	}

	async function withdraw(actionId: string) {
		busy = true;
		try {
			await responseApi.cancelResponse(device.id, actionId);
		} catch (err) {
			failed(err);
		} finally {
			busy = false;
			await load();
		}
	}

	function statusText(status: string): string {
		switch (status) {
			case 'pending':
			case 'running':
				return t('device_response.status_open');
			case 'done':
				return t('device_response.status_done');
			case 'refused':
				return t('device_response.status_refused');
			case 'failed':
				return t('device_response.status_failed');
			default:
				return t('device_response.status_not_carried');
		}
	}

	const ACTION_KEYS: Record<string, string> = {
		end_sessions: 'device_response.end_sessions',
		lock_screen: 'device_response.lock',
		message: 'device_response.message',
		block_sessions: 'device_response.block',
		allow_sessions: 'device_response.allow',
		isolate: 'device_response.isolate',
		release: 'device_response.release'
	};

	function actionLabel(action: string): string {
		const key = ACTION_KEYS[action];
		return key ? t(key) : action;
	}

	const durations = $derived([
		{ value: 0, label: t('device_response.duration_never') },
		...[4, 8, 24].map((h) => ({ value: h, label: t('device_response.duration_hours', { hours: h }) }))
	]);

	const st = $derived(view?.state);
	const caps = $derived(view?.capabilities);
	const recent = $derived((view?.actions ?? []).slice(0, 5));
	const released = $derived(view ? releasedKey(view) : null);
	const allowOutOfDate = $derived(
		!!view &&
			!!st?.isolated &&
			!!st.report?.allow_version &&
			!!view.allow_version &&
			st.report.allow_version !== view.allow_version
	);
	// What this device's client can't do, by name, for the note under the buttons
	const missing = $derived(
		!caps
			? []
			: [
					...(mayRespond && !caps.lock_screen ? [t('device_response.lock')] : []),
					...(mayRespond && !caps.message ? [t('device_response.message')] : []),
					...(mayIsolate && !caps.isolate ? [t('device_response.isolate')] : [])
				]
	);
	const noAddress = $derived(!!view && !!caps?.isolate && !view.allow.length);
</script>

{#if view && st && caps}
	<PanelSection title={t('device_response.title')}>
		{#if st.blocked}
			<p class="rs-state is-warn" data-state="blocked">
				<Icon name="block" />
				{t('device_response.blocked', { by: who(st.blocked_by), time: when(st.blocked_since) })}
			</p>
			{#if st.block_on_device === 'server_only'}
				<p class="rs-note">{t('device_response.block_server_only')}</p>
			{:else if st.block_on_device === 'no'}
				<p class="rs-note">{t('device_response.block_not_on_device')}</p>
			{:else if st.block_on_device === 'yes'}
				<p class="rs-note" data-state="block-enforced">{t('device_response.block_enforced')}</p>
			{:else if st.block_on_device === 'unknown'}
				<p class="rs-note" data-state="block-unreported">{t('device_response.block_not_reported')}</p>
			{/if}
		{/if}
		{#if st.isolation === 'isolated'}
			<p class="rs-state is-danger" data-state="isolated">
				<Icon name="link_off" />
				{t('device_response.isolated', { by: who(st.isolated_by), time: when(st.isolated_since) })}
			</p>
		{:else if st.isolation === 'pending'}
			<p class="rs-state is-warn" data-state="isolation-pending">
				<Icon name="hourglass_empty" />
				{t('device_response.isolation_pending')}
			</p>
		{:else if st.isolation === 'may_have_rolled_back'}
			<p class="rs-state is-warn" data-state="rolled-back">
				<Icon name="undo" />
				{t('device_response.isolation_rolled_back', { minutes: view.rollback_minutes })}
			</p>
		{:else if released}
			<p class="rs-note" data-state="released">{t(released)}</p>
		{/if}
		{#if st.isolated && st.isolated_until}
			<p class="rs-note">{t('device_response.isolated_until', { time: when(st.isolated_until) })}</p>
		{/if}
		{#if allowOutOfDate}
			<p class="rs-note" data-state="allow-out-of-date">{t('device_response.allow_out_of_date')}</p>
		{/if}

		<div class="rs-actions">
			{#if mayRespond}
				<Button size="sm" disabled={busy} onclick={endSessions}>
					{t('device_response.end_sessions')}
				</Button>
				<Button size="sm" disabled={busy || !caps.lock_screen} onclick={lock}
					>{t('device_response.lock')}</Button
				>
				<Button size="sm" disabled={busy || !caps.message} onclick={() => (messageOpen = !messageOpen)}
					>{t('device_response.message')}</Button
				>
				{#if st.blocked}
					<Button size="sm" disabled={busy} onclick={allow}>{t('device_response.allow')}</Button>
				{:else}
					<Button size="sm" disabled={busy} onclick={block}>{t('device_response.block')}</Button>
				{/if}
			{/if}
			{#if mayIsolate}
				{#if st.isolated}
					<Button size="sm" disabled={busy} onclick={release}>{t('device_response.release')}</Button>
				{:else}
					<Button size="sm" variant="danger" disabled={busy || !caps.isolate || noAddress} onclick={isolate}
						>{t('device_response.isolate')}</Button
					>
					{#if caps.isolate}
						<label class="rs-duration">
							{t('device_response.duration')}
							<Select small options={durations} bind:value={hours} />
						</label>
					{/if}
				{/if}
			{/if}
		</div>
		{#if missing.length}
			<p class="rs-note" data-state="needs-client">
				{t('device_response.needs_client', { actions: missing.join(', ') })}
			</p>
		{/if}
		{#if mayIsolate && noAddress && !st.isolated}
			<p class="rs-note" data-state="no-address">{t('device_response.error_address')}</p>
		{/if}

		{#if messageOpen}
			<form
				class="rs-message"
				onsubmit={(e) => {
					e.preventDefault();
					void sendMessage();
				}}
			>
				<label>
					{t('device_response.message_title')}
					<Input maxlength={80} required bind:value={title} />
				</label>
				<label>
					{t('device_response.message_text')}
					<Textarea maxlength={2000} rows={4} required bind:value={text} />
				</label>
				<Button size="sm" variant="primary" type="submit" disabled={busy || !title.trim() || !text.trim()}>
					{t('device_response.message')}
				</Button>
			</form>
		{/if}

		{#if recent.length}
			<h4 class="rs-recent-title">{t('device_response.recent')}</h4>
			<ul class="rs-recent">
				{#each recent as a (a.action_id)}
					<li>
						<span>{actionLabel(a.action)}</span>
						<span class="rs-status">{statusText(a.status)}</span>
						<span class="rs-time">{when(a.finished_at || a.requested_at)}</span>
						{#if (a.status === 'pending' || a.status === 'running') && a.revision === 0 && mayRespond}
							<Button
								size="sm"
								variant="ghost"
								disabled={busy}
								aria-label={t('device_response.withdraw_action', { action: actionLabel(a.action) })}
								onclick={() => withdraw(a.action_id)}
							>
								{t('device_response.withdraw')}
							</Button>
						{/if}
						{#if a.code && a.code !== 'server_only'}
							<span class="rs-code" data-code={a.code}>{codeText(a.code)}</span>
						{/if}
						{#if a.message}
							<span class="rs-device-text">{a.message}</span>
						{/if}
					</li>
				{/each}
			</ul>
		{/if}
	</PanelSection>
{:else if loadError}
	<PanelSection title={t('device_response.title')}>
		<States kind="error" message={loadError} onretry={() => void load()} />
	</PanelSection>
{/if}

<style>
	.rs-state {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		margin: 0 0 0.25rem;
		font-weight: 600;
	}
	.rs-state.is-warn {
		color: var(--warning-text, var(--text));
	}
	.rs-state.is-danger {
		color: var(--danger-text, var(--text));
	}
	.rs-note {
		margin: 0 0 0.5rem;
		color: var(--text-muted);
		font-size: 0.875rem;
	}
	.rs-actions {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		align-items: center;
		margin: 0.5rem 0;
	}
	.rs-duration {
		display: flex;
		align-items: center;
		gap: 0.25rem;
		font-size: 0.875rem;
	}
	.rs-message {
		display: grid;
		gap: 0.5rem;
		margin: 0.5rem 0;
	}
	.rs-message label {
		display: grid;
		gap: 0.25rem;
	}
	.rs-recent-title {
		margin: 0.75rem 0 0.25rem;
		font-size: 0.875rem;
	}
	.rs-recent {
		list-style: none;
		padding: 0;
		margin: 0;
		display: grid;
		gap: 0.25rem;
	}
	.rs-recent li {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		align-items: center;
		font-size: 0.875rem;
	}
	.rs-status,
	.rs-time,
	.rs-code {
		color: var(--text-muted);
	}
	.rs-code,
	.rs-device-text {
		flex-basis: 100%;
	}
	.rs-device-text {
		overflow-wrap: anywhere;
		white-space: pre-line;
	}
</style>
