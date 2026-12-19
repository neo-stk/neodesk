<script lang="ts">
	import { untrack } from 'svelte';
	import { ApiError } from '#lib/api/client.ts';
	import {
		eventModes,
		getEventTarget,
		listEventDeliveries,
		sendTestEvent,
		updateEventTarget,
		type Connection,
		type EventTarget
	} from '#lib/api/wazuh.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import ForwardedDeliveryLog from '#lib/integrations/ForwardedDeliveryLog.svelte';
	import ForwardedEventPicker from '#lib/integrations/ForwardedEventPicker.svelte';
	import { eventLabel } from '#lib/people/forwarding.ts';
	import Button from '#lib/ui/Button.svelte';
	import ChoiceList from '#lib/ui/ChoiceList.svelte';
	import Disclosure from '#lib/ui/Disclosure.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Radio from '#lib/ui/Radio.svelte';
	import SaveBar from '#lib/ui/SaveBar.svelte';
	import States from '#lib/ui/States.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import ValueCopy from '#lib/ui/ValueCopy.svelte';
	import { createForm, FormError } from '#lib/ui/form.svelte.ts';
	import CopyBlock from './CopyBlock.svelte';
	import EventResult from './EventResult.svelte';
	import { eventBody, eventBudgetLimit, eventErrors, eventForm, fieldForError, fileConfig } from './forms.ts';
	import { eventsNotice, FROM_WAZUH_SKIP, pollLoopback } from './results.ts';
	import { offersEventMode, serverOnly } from './reach.svelte.ts';

	let {
		connection,
		initial,
		onchange
	}: {
		connection: Connection;
		initial: EventTarget;
		onchange: () => void;
	} = $props();

	let saved = $state.raw(untrack(() => initial));
	let target = $state.raw(untrack(() => initial));
	const notice = $derived(eventsNotice(target, !!connection.orphaned));
	let command = $state<'send' | 'reload' | null>(null);
	let testError = $state('');
	let pollExpired = $state(false);
	let conflict = $state<'busy' | 'changed' | null>(null);
	let logOpen = $state(false);
	let logLoading = $state(false);
	let deliveryLog = $state<ForwardedDeliveryLog>();
	let active: AbortController | undefined;
	const uid = $props.id();

	const limit = $derived(eventBudgetLimit(connection.request_budget_count));
	const disabled = $derived(
		connection.orphaned || connection.setup_running || command !== null || conflict !== null
	);
	// The API mode of a Wazuh several organizations may share is a
	// server-wide account's: an organization's admin gets the file mode
	const apiServerOnly = $derived(serverOnly(connection));
	const options = $derived(
		eventModes
			.filter((mode) => offersEventMode(mode, target.mode, apiServerOnly))
			.map((mode) => ({
				value: mode,
				title: t(`wazuh.mode_${mode}`),
				description: t(`wazuh.mode_${mode}_hint`)
			}))
	);

	const form = createForm({
		initial: untrack(() => eventForm(initial)),
		validate: (values) =>
			Object.fromEntries(
				Object.entries(eventErrors(values, saved, connection.request_budget_count)).map(([field, key]) => [
					field,
					t(key, { max: formatNumber(limit) })
				])
			),
		submit: async (values) => {
			const body = eventBody(values, saved);
			if (!Object.keys(body).length) return eventForm(saved);
			active?.abort();
			testError = '';
			try {
				saved = await updateEventTarget(connection.id, body);
				target = saved;
				onchange();
				return eventForm(saved);
			} catch (error) {
				if (error instanceof ApiError && (error.code === 'busy' || error.code === 'changed'))
					conflict = error.code;
				throw new FormError(
					error instanceof Error ? error.message : t('errors.server_error'),
					fieldForError(error, values)
				);
			} finally {
				if (target.last_loopback?.state === 'pending') void follow(target.last_loopback);
			}
		}
	});

	const keep = $derived([
		...target.eligible_event_types,
		...form.values.events.filter((type) => !target.eligible_event_types.includes(type))
	]);

	function controller() {
		active?.abort();
		active = new AbortController();
		return active;
	}

	async function follow(initialResult: EventTarget['last_loopback'], current = controller()) {
		pollExpired = false;
		try {
			const result = await pollLoopback(
				initialResult,
				(signal) => getEventTarget(connection.id, signal),
				(next) => (target = next),
				current.signal
			);
			if (current.signal.aborted) return;
			pollExpired = result?.state === 'pending';
			if (initialResult?.state === 'pending' && !pollExpired) {
				if (!form.dirty && !form.busy) {
					saved = target;
					form.reset(eventForm(target));
				}
				onchange();
				if (logOpen) void deliveryLog?.load();
			}
		} catch (error) {
			if (!current.signal.aborted)
				testError = error instanceof Error ? error.message : t('errors.server_error');
		}
	}

	$effect(() => {
		const incoming = initial;
		untrack(() => {
			if (!form.dirty && !form.busy && !command) {
				saved = incoming;
				target = incoming;
				form.reset(eventForm(incoming));
				void follow(incoming.last_loopback);
			} else {
				target = { ...target, state: incoming.state, reason: incoming.reason };
			}
		});
	});
	$effect(() => () => active?.abort());

	async function send() {
		if (command || form.dirty || form.busy) return;
		const current = controller();
		command = 'send';
		testError = '';
		try {
			const result = await sendTestEvent(connection.id, current.signal);
			if (current.signal.aborted) return;
			target = { ...target, last_loopback: result };
			command = null;
			onchange();
			await follow(result, current);
		} catch (error) {
			if (!current.signal.aborted) {
				if (error instanceof ApiError && (error.code === 'busy' || error.code === 'changed'))
					conflict = error.code;
				testError = error instanceof Error ? error.message : t('errors.server_error');
			}
		} finally {
			if (!current.signal.aborted) command = null;
		}
	}

	async function reload() {
		if (command || form.busy) return;
		const current = controller();
		command = 'reload';
		testError = '';
		try {
			const next = await getEventTarget(connection.id, current.signal);
			if (current.signal.aborted) return;
			target = next;
			if (conflict || !form.dirty) {
				saved = next;
				form.reset(eventForm(next));
			}
			conflict = null;
			command = null;
			await follow(next.last_loopback, current);
		} catch (error) {
			if (!current.signal.aborted)
				testError = error instanceof Error ? error.message : t('errors.server_error');
		} finally {
			if (!current.signal.aborted) command = null;
		}
	}
</script>

<FormSection title={t('wazuh.events_title')} id="wazuh-events">
	{#if connection.scope === 'organization'}
		<p class="note">{t('wazuh.organization_events')}</p>
	{/if}
	{#if notice}
		<Notice tone="warning" message={t(notice.key)}>
			{#if notice.reason}<p lang="en">{notice.reason}</p>{/if}
		</Notice>
	{:else if target.state === 'checking_version'}
		<p class="note">{t('wazuh.checking_version')}</p>
	{/if}

	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		<fieldset disabled={disabled || form.busy}>
			<legend class="sr-only">{t('wazuh.events_title')}</legend>
			<Switch label={t('wazuh.send_events')} bind:checked={form.values.enabled} />
			<ChoiceList label={t('wazuh.delivery_mode')} choices={options} bind:value={form.values.mode} />
			{#if apiServerOnly}<p class="note">{t('api_errors.wazuh_event_mode_server_only')}</p>{/if}
			{#if form.errors.mode}<p class="error" role="alert">{form.errors.mode}</p>{/if}

			{#if form.values.mode === 'file'}
				<div class="file">
					<p><strong>{t('wazuh.file_path')}</strong></p>
					{#if saved.file_path}
						<ValueCopy value={saved.file_path} label={t('wazuh.file_path')} />
						<p class="note">{t('wazuh.file_docker_hint')}</p>
						<p class="note">{t('wazuh.agent_config_hint')}</p>
						<CopyBlock value={fileConfig(saved.file_path)} label={t('wazuh.agent_config')} />
					{:else}
						<p class="note">{t('wazuh.save_file_mode')}</p>
					{/if}
				</div>
			{:else if form.values.mode === 'api'}
				<Field
					label={t('wazuh.event_budget')}
					hint={t(limit ? 'wazuh.event_budget_hint' : 'wazuh.event_budget_unavailable', {
						max: formatNumber(limit)
					})}
					error={form.errors.request_budget_count}
				>
					{#snippet children(field)}
						<Input
							{...field}
							width="short"
							inputmode="numeric"
							disabled={limit === 0}
							bind:value={form.values.request_budget_count}
						/>
					{/snippet}
				</Field>
			{:else}
				<Field
					label={t('wazuh.syslog_address')}
					hint={t('wazuh.syslog_address_hint')}
					required
					error={form.errors.syslog_address}
				>
					{#snippet children(field)}
						<Input {...field} autocomplete="off" spellcheck={false} bind:value={form.values.syslog_address} />
					{/snippet}
				</Field>
			{/if}

			<FormSection title={t('auditforward.section_events')}>
				<div role="radiogroup" aria-label={t('auditforward.section_events')}>
					<Radio
						name="{uid}-event-choice"
						label={t('wazuh.all_events')}
						value={1}
						group={form.values.all ? 1 : 0}
						onchange={() => (form.values.all = true)}
					/>
					<Radio
						name="{uid}-event-choice"
						label={t('wazuh.pick_events')}
						value={0}
						group={form.values.all ? 1 : 0}
						onchange={() => (form.values.all = false)}
					/>
				</div>
				{#if !form.values.all}
					<ForwardedEventPicker events={keep} bind:selected={form.values.events} error={form.errors.events} />
				{/if}
				<Switch
					label={t('wazuh.custom_fields')}
					hint={t('wazuh.custom_fields_hint')}
					bind:checked={form.values.custom_fields}
				/>
				<Switch
					label={t('webhooks.file_names')}
					hint={t('webhooks.file_names_hint')}
					bind:checked={form.values.include_file_names}
				/>
			</FormSection>
		</fieldset>

		{#if conflict}
			<Notice tone="warning" message={t(conflict === 'busy' ? 'wazuh.busy_help' : 'wazuh.changed_help')} />
		{/if}
		{#if !disabled}
			<SaveBar {form} label={t('wazuh.save_events')} />
		{:else if !conflict && form.status.state === 'error'}
			<States kind="error" message={form.status.message} />
		{/if}
	</form>

	<div class="commands">
		<Button
			flush
			busy={command === 'send' || (target.last_loopback?.state === 'pending' && !testError && !pollExpired)}
			disabled={target.state === 'disabled' ||
				target.last_loopback?.state === 'pending' ||
				form.dirty ||
				form.busy ||
				disabled}
			onclick={send}>{t('wazuh.send_test_event')}</Button
		>
		{#if testError || conflict || pollExpired}
			<Button busy={command === 'reload'} onclick={reload}>
				{t(conflict ? 'wazuh.reload' : 'wazuh.loopback_refresh')}
			</Button>
		{/if}
	</div>
	{#if testError}<Notice tone="danger" message={testError} role="alert" />{/if}
	<div class="live" aria-live="polite">
		<EventResult {target} />
		{#if pollExpired}<p class="note">{t('wazuh.loopback_wait_expired')}</p>{/if}
	</div>

	<Disclosure title={t('auditforward.deliveries')} level={4} bind:open={logOpen}>
		{#if logOpen}
			<ForwardedDeliveryLog
				eventName={(type) =>
					type === 'integration.heartbeat' ? t('wazuh.event_heartbeat') : eventLabel(type, t)}
				name={connection.name}
				skipReason={(d) => (d.last_error === FROM_WAZUH_SKIP ? t('wazuh.delivery_skipped_from_wazuh') : '')}
				loadDeliveries={(signal) => listEventDeliveries(connection.id, { signal })}
				bind:this={deliveryLog}
				bind:loading={logLoading}
			/>
			<div class="commands">
				<Button busy={logLoading} onclick={() => void deliveryLog?.load()}>{t('actions.refresh')}</Button>
			</div>
		{/if}
	</Disclosure>
</FormSection>

<style>
	fieldset {
		display: grid;
		gap: var(--space-4);
		min-width: 0;
		margin: 0;
		padding: 0;
		border: 0;
	}
	fieldset > :global(.form-group),
	fieldset > :global(.form-section) {
		margin-block-start: 0;
		margin-block-end: 0;
	}
	.file {
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.file p {
		margin: 0 0 var(--space-2);
	}
	.file .note {
		margin-block-start: var(--space-3);
	}
	.note {
		margin: 0;
		color: var(--text-muted);
	}
	.commands {
		--flush-start-gutter: calc(var(--control-pad-x) + 1px);
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
	.error {
		margin: 0;
		color: var(--danger-text, var(--danger));
	}
	.live:empty {
		display: none;
	}
</style>
