<!--
  Add or change a notification channel. A new one starts with the service
  (six cards; the names are the services' own); the rest of the form
  shows once one is picked. Then the name, the fields that service needs
  and nothing else (lib/integrations/channels.ts KIND_FIELDS) with one
  line on where to get the URL or token, the events with quick picks
  that tick a group in one click, the scope (the webhook sheet's), the
  language and time zone of the messages, and whether it is on. The
  service of a channel that exists can't change.

  Stored secrets come back as ********: a field left so keeps the value,
  an empty optional one removes it. Channels have no signing secret and
  no custom headers. Refusals of the server (code invalid_<field>, with
  settings.<key> and secrets.<key>) go on their field with the server's
  message.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { ApiError } from '#lib/api/client.ts';
	import { createTarget, MASK, updateTarget, type Target } from '#lib/api/integrations.ts';
	import { timeZones } from '#lib/i18n/format.ts';
	import { i18n, t, tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import { createForm, FormError } from '#lib/ui/form.svelte.ts';
	import {
		channelBody,
		channelProblems,
		channelValues,
		CHANNEL_KINDS,
		fieldsOf,
		priorities,
		QUICK_PICKS,
		quickPickEvents,
		quickPickOn,
		refusedChannelField,
		serviceName,
		toggleQuickPick,
		withKind,
		type ChannelKind,
		type ChannelValues
	} from './channels.ts';
	import {
		channelProblemText,
		fieldHint,
		fieldLabel,
		priorityLabel,
		quickPickLabel,
		serviceBlurb,
		serviceHint
	} from './channel-words.ts';
	import EventPicker from './EventPicker.svelte';
	import ScopeFields, { type ScopeChoice, type ScopeErrors } from './ScopeFields.svelte';
	import { MAX_NAME } from './webhooks.ts';

	let {
		target,
		events,
		orgs,
		groups,
		scopeErrors,
		onscopesretry,
		onclose,
		onsaved
	}: {
		target: Target | null;
		/** The events the server lists, in its order */
		events: readonly string[];
		orgs: readonly ScopeChoice[];
		groups: readonly ScopeChoice[];
		scopeErrors: ScopeErrors;
		onscopesretry: () => void;
		onclose: () => void;
		onsaved: (target: Target) => void;
	} = $props();

	const uid = $props.id();
	/** The target being changed; '' for a new one */
	const editId = untrack(() => target?.id ?? '');
	const creating = !editId;

	const form = createForm<ChannelValues>({
		id: 'channel-form',
		initial: untrack(() => channelValues(target, events)),
		validate: (v) => {
			const out: Record<string, string> = {};
			for (const [field, p] of Object.entries(channelProblems(v))) if (p) out[field] = channelProblemText(p);
			return Object.keys(out).length ? out : null;
		},
		submit: async (v) => {
			try {
				const saved = creating
					? await createTarget(channelBody(v, true))
					: await updateTarget(editId, channelBody(v, false));
				onsaved(saved);
			} catch (err) {
				if (err instanceof ApiError) {
					const field = refusedChannelField(err.code);
					if (field) throw new FormError(err.message || t('errors.server_error'), field);
				}
				throw err;
			}
		}
	});

	const v = $derived(form.values);
	const kind = $derived(v.kind);
	const fields = $derived(fieldsOf(kind));
	/** A secret the server has stored for this channel (answered as the mask) */
	const stored = (key: string) => !!target && target.secrets[key] === MASK;

	function pick(next: ChannelKind) {
		if (next === v.kind) return;
		const after = withKind(form.values, next);
		form.values.kind = after.kind;
		form.values.priority = after.priority;
	}

	const languages = $derived.by(() => {
		const list = i18n.available.map((l) => ({ value: l.code, label: l.native || l.name || l.code }));
		// A language set on the channel that this console doesn't have stays pickable
		if (v.language && !list.some((l) => l.value === v.language))
			list.unshift({ value: v.language, label: v.language });
		return [
			{ value: '', label: tf('channels.ui.language_default', 'The server’s default language') },
			...list
		];
	});
	const zones = $derived(
		timeZones({ none: tf('channels.ui.time_zone_default', 'The server’s time zone'), current: v.time_zone })
	);
</script>

<Sheet
	title={creating
		? tf('channels.ui.add', 'Add notification channel')
		: tf('channels.ui.edit_title', 'Change channel {name}', { name: target?.name ?? '' })}
	subtitle={tf(
		'channels.ui.sheet_desc',
		'The server posts a short message to the service for each event you pick, with a link back to the console.'
	)}
	status={form.status.message}
	statusTone={form.status.state === 'error' ? 'error' : 'neutral'}
	class="channel-sheet"
	wide
	{onclose}
>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		{#if creating}
			<FormSection title={tf('channels.ui.service', 'Service')}>
				<div
					class="services"
					id="channel-kind"
					role="radiogroup"
					aria-label={tf('channels.ui.service', 'Service')}
					aria-invalid={form.errors.kind ? 'true' : undefined}
					aria-describedby={form.errors.kind ? `${uid}-kind-error` : undefined}
				>
					{#each CHANNEL_KINDS as k (k)}
						<label class={['service', v.kind === k && 'is-picked']} data-testid="channel-kind-{k}">
							<input
								type="radio"
								name="{uid}-kind"
								value={k}
								checked={v.kind === k}
								onchange={() => pick(k)}
							/>
							<span class="service-name">{serviceName(k)}</span>
							<span class="service-blurb">{serviceBlurb(k)}</span>
						</label>
					{/each}
				</div>
				{#if form.errors.kind}
					<p class="field-error" id="{uid}-kind-error" role="alert">{form.errors.kind}</p>
				{/if}
			</FormSection>
		{/if}

		{#if kind}
			<FormSection title={creating ? serviceName(kind) : tf('channels.ui.where', 'Where to post')}>
				{#if !creating}
					<p class="service-fixed" data-testid="channel-service">
						{tf('channels.ui.service_is', 'Service: {service}', { service: serviceName(kind) })}
					</p>
				{/if}
				<p class="section-hint service-hint" id="channel-hint">{serviceHint(kind)}</p>
				<Field id="channel-name" label={tf('channels.ui.name', 'Name')} error={form.errors.name} width="host">
					{#snippet children(f)}
						<Input {...f} maxlength={MAX_NAME} required autocomplete="off" bind:value={form.values.name} />
					{/snippet}
				</Field>
				{#each fields as fd (fd.key)}
					<Field
						id="channel-{fd.key.replaceAll('_', '-')}"
						label={fieldLabel(kind, fd)}
						hint={fieldHint(kind, fd, stored(fd.key)) || undefined}
						error={form.errors[fd.key]}
						required={fd.required}
						width={fd.type === 'priority' ? 'medium' : 'host'}
					>
						{#snippet children(f)}
							{#if fd.type === 'priority'}
								<Select
									{...f}
									options={priorities(fd).map((n) => ({ value: String(n), label: priorityLabel(n, fd) }))}
									bind:value={form.values[fd.key]}
								/>
							{:else}
								<Input
									{...f}
									type={fd.type === 'secret' ? 'password' : fd.type === 'url' ? 'url' : 'text'}
									class="mono"
									maxlength={2000}
									autocomplete={fd.type === 'secret' ? 'new-password' : 'off'}
									spellcheck={false}
									onfocus={(e) => {
										if (e.currentTarget.value === MASK) e.currentTarget.select();
									}}
									bind:value={form.values[fd.key]}
								/>
							{/if}
						{/snippet}
					</Field>
				{/each}
			</FormSection>

			<EventPicker
				id="channel-events"
				{events}
				bind:selected={form.values.events}
				error={form.errors.events}
				hint={tf(
					'channels.ui.events_hint',
					'The channel gets a message for each event ticked here. The quick picks tick a group in one click.'
				)}
			>
				{#snippet top()}
					<div class="picks" role="group" aria-label={tf('channels.ui.picks', 'Quick picks')}>
						{#each QUICK_PICKS as p (p)}
							{#if quickPickEvents(p, events).length}
								<Button
									size="sm"
									id="channel-pick-{p}"
									aria-pressed={quickPickOn(p, v.events, events)}
									onclick={() => (form.values.events = toggleQuickPick(p, v.events, events))}
									>{quickPickLabel(p)}</Button
								>
							{/if}
						{/each}
					</div>
				{/snippet}
			</EventPicker>

			<ScopeFields
				idPrefix="channel"
				bind:scopeType={form.values.scope_type}
				bind:scopeId={form.values.scope_id}
				{orgs}
				{groups}
				listErrors={scopeErrors}
				onretry={onscopesretry}
				error={form.errors.scope_id}
			/>

			<FormSection title={tf('channels.ui.messages', 'Messages')}>
				<Field
					id="channel-language"
					label={tf('channels.ui.language', 'Language')}
					hint={tf('channels.ui.language_hint', 'The language the messages are written in.')}
					error={form.errors.language}
					width="host"
				>
					{#snippet children(f)}
						<Select {...f} options={languages} bind:value={form.values.language} />
					{/snippet}
				</Field>
				<Field
					id="channel-time-zone"
					label={tf('channels.ui.time_zone', 'Time zone')}
					hint={tf('channels.ui.time_zone_hint', 'Times in the messages are given in this time zone.')}
					error={form.errors.time_zone}
					width="host"
				>
					{#snippet children(f)}
						<Select {...f} options={zones} bind:value={form.values.time_zone} />
					{/snippet}
				</Field>
				<Switch
					id="channel-enabled"
					label={tf('channels.ui.enabled', 'On')}
					hint={tf('channels.ui.enabled_hint', 'Off, the server sends nothing to this channel.')}
					bind:checked={form.values.enabled}
				/>
			</FormSection>
		{/if}
	</form>
	{#snippet footer()}
		<Button class="sheet-footer-start" onclick={onclose}>{t('actions.cancel')}</Button>
		<Button variant="primary" type="submit" form={form.id} busy={form.busy}
			>{creating ? tf('channels.ui.add_short', 'Add channel') : t('actions.save')}</Button
		>
	{/snippet}
</Sheet>

<style>
	form :global(.form-input.mono) {
		font-family: var(--mono);
	}
	.section-hint {
		margin: 0;
		max-width: var(--measure);
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.field-error {
		margin: 0;
		color: var(--danger-text, var(--danger));
		font-size: var(--text-sm);
	}
	.services {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(12rem, 1fr));
		gap: var(--space-2);
	}
	.service {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: var(--space-1);
		padding: var(--space-3) var(--space-4);
		border: 1px solid var(--rule);
		border-radius: var(--radius);
		cursor: pointer;
		min-width: 0;
	}
	.service:hover {
		border-color: var(--text-muted);
	}
	.service.is-picked {
		border-color: var(--accent);
		background: var(--accent-tint);
		box-shadow: inset 3px 0 0 var(--accent);
	}
	.service:has(input:focus-visible) {
		outline: var(--focus-ring);
		outline-offset: var(--focus-offset);
	}
	.service input {
		position: absolute;
		opacity: 0;
		inset: 0;
		margin: 0;
		cursor: pointer;
	}
	.service-name {
		font-weight: var(--strong);
	}
	.service-blurb {
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.service-fixed {
		margin: 0;
		font-weight: var(--strong);
	}
	.picks {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
	.picks :global(button[aria-pressed='true']) {
		border-color: var(--accent);
		background: var(--accent-tint);
		color: var(--text);
	}
</style>
