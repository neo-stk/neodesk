<!--
  Add or change a webhook: its name and address, the events (checkboxes in
  groups, a group's box ticks all of it), the scope (every device, one
  organization or one device group, picked from the lists the console
  has), custom headers as name and value rows, and whether it is on.

  Stored header values come back as ********; a row left so keeps its
  value, a row whose name changed needs a value of its own, and so does
  every row when the address leads to another server. The signing
  secret is made by the server: shown once after Add, and after New
  secret, which this sheet offers for a webhook that exists. Refusals of
  the server go on their field (code invalid_<field>).
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { ApiError } from '#lib/api/client.ts';
	import { createTarget, MASK, updateTarget, type Target } from '#lib/api/integrations.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import IconButton from '#lib/ui/IconButton.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import { createForm, FormError } from '#lib/ui/form.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import EventPicker from './EventPicker.svelte';
	import ScopeFields, { type ScopeChoice, type ScopeErrors } from './ScopeFields.svelte';
	import {
		hasMoved,
		headerProblem,
		MAX_HEADERS,
		MAX_NAME,
		refusedField,
		webhookBody,
		webhookProblems,
		webhookValues,
		type WebhookValues
	} from './webhooks.ts';
	import { problemText, refusedText } from './words.ts';

	let {
		target,
		events,
		orgs,
		groups,
		scopeErrors,
		onscopesretry,
		onclose,
		onsaved,
		onrotate
	}: {
		target: Target | null;
		/** The events the server lists, in its order */
		events: readonly string[];
		orgs: readonly ScopeChoice[];
		groups: readonly ScopeChoice[];
		scopeErrors: ScopeErrors;
		onscopesretry: () => void;
		onclose: () => void;
		/** The webhook as saved, and its secret when the server made one */
		onsaved: (target: Target, secret: string) => void;
		onrotate?: (() => void) | undefined;
	} = $props();

	const uid = $props.id();
	/** The target being changed; '' for a new one */
	const editId = untrack(() => target?.id ?? '');
	const creating = !editId;
	const storedUrl = untrack(() => target?.url ?? '');

	const form = createForm<WebhookValues>({
		id: 'webhook-form',
		initial: untrack(() => webhookValues(target)),
		validate: (v) => {
			const out: Record<string, string> = {};
			for (const [field, p] of Object.entries(webhookProblems(v, storedUrl)))
				if (p) out[field] = problemText(p);
			return Object.keys(out).length ? out : null;
		},
		submit: async (v) => {
			try {
				const saved = creating
					? await createTarget(webhookBody(v, true))
					: await updateTarget(editId, webhookBody(v, false));
				onsaved(saved, creating ? saved.secret : '');
			} catch (err) {
				if (err instanceof ApiError) {
					const field = refusedField(err.code);
					if (field) throw new FormError(refusedText(field), field);
				}
				throw err;
			}
		}
	});

	const v = $derived(form.values);
	const headerAt = $derived(headerProblem(v.headers, hasMoved(v, storedUrl)));

	function addHeader() {
		form.values.headers = [...v.headers, { name: '', value: '', stored: '' }];
		queueMicrotask(() =>
			document.querySelector<HTMLInputElement>(`#${uid}-headers .header-row:last-child input`)?.focus()
		);
	}

	function removeHeader(i: number) {
		form.values.headers = v.headers.filter((_, n) => n !== i);
	}
</script>

<Sheet
	title={creating
		? tf('webhooks.add', 'Add webhook')
		: tf('webhooks.edit_title', 'Change webhook {name}', { name: target?.name ?? '' })}
	subtitle={tf(
		'webhooks.sheet_desc',
		'Each event goes out as a JSON POST signed with the webhook’s secret. Failed deliveries are tried again with growing pauses.'
	)}
	status={form.status.message}
	statusTone={form.status.state === 'error' ? 'error' : 'neutral'}
	class="webhook-sheet"
	wide
	{onclose}
>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		<Field id="webhook-name" label={tf('webhooks.name', 'Name')} error={form.errors.name} width="host">
			{#snippet children(f)}
				<Input {...f} maxlength={MAX_NAME} required autocomplete="off" bind:value={form.values.name} />
			{/snippet}
		</Field>
		<Field
			id="webhook-url"
			label={tf('webhooks.url', 'Address')}
			hint={tf(
				'webhooks.url_hint',
				'Where the events go, such as https://hooks.example.com/neodesk. Addresses on your network work; loopback and cloud metadata addresses are refused.'
			)}
			error={form.errors.url}
		>
			{#snippet children(f)}
				<Input
					{...f}
					type="url"
					class="mono"
					maxlength={2000}
					required
					autocomplete="off"
					spellcheck={false}
					bind:value={form.values.url}
				/>
			{/snippet}
		</Field>

		<EventPicker
			id="webhook-events"
			{events}
			bind:selected={form.values.events}
			error={form.errors.events}
			hint={tf('webhooks.events_hint', 'The webhook gets only the events ticked here.')}
		/>

		<ScopeFields
			idPrefix="webhook"
			bind:scopeType={form.values.scope_type}
			bind:scopeId={form.values.scope_id}
			{orgs}
			{groups}
			listErrors={scopeErrors}
			onretry={onscopesretry}
			error={form.errors.scope_id}
		/>

		<FormSection title={tf('webhooks.headers', 'Custom headers')}>
			<p class="section-hint" id="{uid}-headers-hint">
				{tf(
					'webhooks.headers_hint',
					'Sent with every delivery, such as Authorization for a system that wants a token. Saved values show as ********; leave them as they are to keep them.'
				)}
			</p>
			{#if form.errors.headers}<p class="field-error" role="alert">{form.errors.headers}</p>{/if}
			{#if v.headers.length}
				<div class="headers" id="{uid}-headers" role="group" aria-describedby="{uid}-headers-hint">
					{#each form.values.headers as h, i (i)}
						{@const bad = headerAt?.index === i}
						<div class="header-row">
							<Input
								aria-label={tf('webhooks.header_name', 'Header name {n}', { n: formatNumber(i + 1) })}
								placeholder={tf('webhooks.header_name_placeholder', 'Name')}
								class="mono"
								autocomplete="off"
								spellcheck={false}
								maxlength={100}
								invalid={bad && !!form.errors.headers}
								bind:value={h.name}
							/>
							<Input
								aria-label={tf('webhooks.header_value', 'Value of header {n}', { n: formatNumber(i + 1) })}
								placeholder={tf('webhooks.header_value_placeholder', 'Value')}
								class="mono"
								autocomplete="off"
								spellcheck={false}
								maxlength={4096}
								invalid={bad && !!form.errors.headers}
								onfocus={(e) => {
									if (e.currentTarget.value === MASK) e.currentTarget.select();
								}}
								bind:value={h.value}
							/>
							<IconButton
								icon={ICONS.delete}
								label={tf('webhooks.header_remove', 'Remove header {name}', {
									name: h.name || String(i + 1)
								})}
								onclick={() => removeHeader(i)}
							/>
						</div>
					{/each}
				</div>
			{/if}
			<Button
				flush
				size="sm"
				icon={ICONS.add}
				id="webhook-header-add"
				disabled={v.headers.length >= MAX_HEADERS}
				onclick={addHeader}>{tf('webhooks.header_add', 'Add a header')}</Button
			>
		</FormSection>

		<FormSection title={tf('webhooks.section_more', 'Signing and state')}>
			{#if !creating}
				<div class="secret-row">
					<p class="section-hint">
						{tf(
							'webhooks.secret_kept',
							'The signing secret is stored encrypted and was shown once. Make a new one if it got lost or leaked; the old one stops working then.'
						)}
					</p>
					{#if onrotate}
						<Button size="sm" icon={ICONS.password} class="act-rotate" onclick={onrotate}
							>{tf('webhooks.rotate', 'New secret')}</Button
						>
					{/if}
				</div>
			{:else}
				<p class="section-hint">
					{tf(
						'webhooks.secret_made',
						'The server makes the signing secret and shows it once, after you add the webhook.'
					)}
				</p>
			{/if}
			<Checkbox
				id="webhook-file-names"
				label={tf('webhooks.file_names', 'Send file names')}
				hint={tf(
					'webhooks.file_names_hint',
					'File transfers then name the file and its folder. File names are personal data: send them only where you may keep them.'
				)}
				bind:checked={form.values.fileNames}
			/>
			<Switch
				id="webhook-enabled"
				label={tf('webhooks.enabled', 'On')}
				hint={tf('webhooks.enabled_hint', 'Off, the server sends nothing and drops the events meant for it.')}
				bind:checked={form.values.enabled}
			/>
		</FormSection>
	</form>
	{#snippet footer()}
		<Button class="sheet-footer-start" onclick={onclose}>{t('actions.cancel')}</Button>
		<Button variant="primary" type="submit" form={form.id} busy={form.busy}
			>{creating ? tf('webhooks.add', 'Add webhook') : t('actions.save')}</Button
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
	.headers {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
		margin-bottom: var(--space-2);
	}
	.header-row {
		display: grid;
		grid-template-columns: minmax(8rem, 1fr) minmax(10rem, 2fr) auto;
		gap: var(--space-2);
		align-items: center;
	}
	.secret-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-2) var(--space-4);
	}
	@media (max-width: 560px) {
		.header-row {
			grid-template-columns: minmax(0, 1fr) auto;
		}
		.header-row > :global(:nth-child(2)) {
			grid-column: 1;
		}
	}
</style>
