<!--
  Add or edit a Zammad ticket sync connection: connection credentials and
  scope, Zammad settings, field/assignee mappings, incoming webhook setup,
  and saved-connection actions (Test connection, Sync now, Load from Zammad).
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { ApiError } from '#lib/api/client.ts';
	import {
		createTicketSyncConnection,
		discoverTicketSync,
		MASK,
		refusedField,
		runTicketSync,
		testTicketSyncConnection,
		updateTicketSyncConnection,
		type Discovery,
		type TicketSyncConnection
	} from '#lib/api/ticket-sync.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import IconButton from '#lib/ui/IconButton.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import ValueField from '#lib/ui/ValueField.svelte';
	import { createForm, FormError } from '#lib/ui/form.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import ScopeFields, { type ScopeChoice, type ScopeErrors } from '../ScopeFields.svelte';
	import {
		buildPayload,
		formValuesOf,
		LOCAL_PRIORITIES,
		LOCAL_STATUSES,
		needsNewToken,
		plainHttp,
		pollsOff,
		type TicketSyncFormValues
	} from './model.ts';

	let {
		connection,
		orgs,
		groups,
		scopeErrors,
		onscopesretry,
		onclose,
		onsaved,
		onchanged,
		onrotate,
		onlog,
		ondelete
	}: {
		connection: TicketSyncConnection | null;
		orgs: readonly ScopeChoice[];
		groups: readonly ScopeChoice[];
		scopeErrors: ScopeErrors;
		onscopesretry: () => void;
		onclose: () => void;
		onsaved: (conn: TicketSyncConnection, webhookSecret: string) => void;
		onchanged: (conn: TicketSyncConnection) => void;
		onrotate?: (() => void) | undefined;
		onlog?: (() => void) | undefined;
		ondelete?: (() => void) | undefined;
	} = $props();

	const URL_EXAMPLE = 'https://zammad.example.com';
	const EMAIL_EXAMPLE = 'helpdesk@example.com';
	const STATE_EXAMPLE = 'open';
	const PRIORITY_EXAMPLE = '2 normal';

	const uid = $props.id();
	const editId = $derived(connection?.id ?? '');
	const creating = $derived(!editId);

	let discovered = $state.raw<Discovery | null>(null);
	let actionStatus = $state<{ message: string; tone: 'neutral' | 'ok' | 'error' } | null>(null);
	let testing = $state(false);
	let running = $state(false);
	let discovering = $state(false);

	function mapRefusedField(field: string): keyof TicketSyncFormValues | undefined {
		const map: Record<string, keyof TicketSyncFormValues> = {
			name: 'name',
			url: 'url',
			scope_id: 'scope_id',
			'secrets.api_token': 'api_token',
			'settings.group': 'group',
			'settings.default_customer': 'default_customer',
			'settings.link_field': 'link_field',
			'settings.poll_interval_seconds': 'poll_interval_seconds'
		};
		return map[field];
	}

	const form = createForm<TicketSyncFormValues>({
		id: 'ticketsync-form',
		initial: untrack(() => formValuesOf(connection)),
		validate: (v) => {
			const out: Partial<Record<keyof TicketSyncFormValues, string>> = {};
			if (!v.name.trim()) out.name = t('common.name_required');
			if (!v.url.trim()) out.url = tf('webhooks.problem_url_missing', 'Enter the address.');
			if (!v.group.trim()) out.group = t('ticketsync.group_hint');
			if (!creating && needsNewToken(v, connection)) {
				out.api_token = t('ticketsync.api_token_hint');
			} else if (creating && !v.api_token.trim()) {
				out.api_token = t('ticketsync.api_token_hint');
			}
			const poll = v.poll_interval_seconds.trim();
			if (poll !== '') {
				const n = Number(poll);
				if (!Number.isInteger(n) || (n !== 0 && (n < 60 || n > 86400))) {
					out.poll_interval_seconds = t('ticketsync.poll_interval_hint');
				}
			}
			return Object.keys(out).length ? out : null;
		},
		submit: async (v) => {
			try {
				const saved = creating
					? await createTicketSyncConnection(buildPayload(v, true))
					: await updateTicketSyncConnection(editId, buildPayload(v, false));
				actionStatus = null;
				onsaved(saved, creating ? saved.webhook_secret : '');
			} catch (err) {
				if (err instanceof ApiError) {
					const rawField = refusedField(err.code ?? undefined);
					const field = rawField ? mapRefusedField(rawField) : undefined;
					if (field) throw new FormError(err.message, field);
				}
				throw err;
			}
		}
	});

	const localStatusOptions = $derived([
		{ value: '', label: '–' },
		...LOCAL_STATUSES.map((s) => ({ value: s, label: t(`tickets.status_${s}`) }))
	]);
	const localPriorityOptions = $derived([
		{ value: '', label: '–' },
		...LOCAL_PRIORITIES.map((p) => ({ value: p, label: t(`tickets.priority_${p}`) }))
	]);
	const internalOptions = $derived([
		{ value: 'internal', label: t('ticketsync.internal_internal') },
		{ value: 'off', label: t('ticketsync.internal_off') }
	]);

	function requireSaved(): boolean {
		if (creating || form.dirty) {
			actionStatus = { message: t('ticketsync.save_first'), tone: 'neutral' };
			return false;
		}
		return true;
	}

	async function doTest() {
		if (!requireSaved() || testing) return;
		testing = true;
		actionStatus = null;
		try {
			const res = await testTicketSyncConnection(editId);
			if (res.ok) {
				const msg = res.warning
					? `${t('ticketsync.test_ok', { user: res.user || 'Zammad' })} ${res.warning}`
					: t('ticketsync.test_ok', { user: res.user || 'Zammad' });
				actionStatus = { message: msg, tone: 'ok' };
			} else {
				actionStatus = { message: res.error || t('ticketsync.test_failed'), tone: 'error' };
			}
		} catch (err) {
			actionStatus = {
				message: err instanceof Error ? err.message : t('ticketsync.test_failed'),
				tone: 'error'
			};
		} finally {
			testing = false;
		}
	}

	async function doDiscover() {
		if (!requireSaved() || discovering) return;
		discovering = true;
		actionStatus = null;
		try {
			discovered = await discoverTicketSync(editId);
			const msg = discovered.warning
				? `${t('ticketsync.discover_done')} ${discovered.warning}`
				: t('ticketsync.discover_done');
			actionStatus = { message: msg, tone: 'ok' };
		} catch (err) {
			actionStatus = {
				message: err instanceof Error ? err.message : t('errors.server_error'),
				tone: 'error'
			};
		} finally {
			discovering = false;
		}
	}

	async function doRun() {
		if (!requireSaved() || running) return;
		running = true;
		actionStatus = null;
		try {
			const res = await runTicketSync(editId);
			if (res.ok) {
				const r = res.result;
				actionStatus = {
					message: t('ticketsync.run_done', {
						imported: r.imported,
						updated: r.updated,
						comments: r.comments,
						files: r.files,
						skipped: r.skipped,
						failed: r.failed
					}),
					tone: 'ok'
				};
				if (connection) onchanged(connection);
			} else {
				actionStatus = { message: res.error || t('ticketsync.run_failed'), tone: 'error' };
			}
		} catch (err) {
			actionStatus = {
				message: err instanceof Error ? err.message : t('ticketsync.run_failed'),
				tone: 'error'
			};
		} finally {
			running = false;
		}
	}

	function addStatusRow() {
		form.values.status_from_remote = [...form.values.status_from_remote, { key: '', value: 'open' }];
	}
	function removeStatusRow(i: number) {
		form.values.status_from_remote = form.values.status_from_remote.filter((_, idx) => idx !== i);
	}
	function addPriorityRow() {
		form.values.priority_from_remote = [...form.values.priority_from_remote, { key: '', value: 'medium' }];
	}
	function removePriorityRow(i: number) {
		form.values.priority_from_remote = form.values.priority_from_remote.filter((_, idx) => idx !== i);
	}
	function addAssigneeRow() {
		form.values.assignee_rows = [...form.values.assignee_rows, { key: '', value: '' }];
	}
	function removeAssigneeRow(i: number) {
		form.values.assignee_rows = form.values.assignee_rows.filter((_, idx) => idx !== i);
	}
</script>

<Sheet
	title={creating ? t('ticketsync.add') : t('ticketsync.edit_title', { name: connection?.name ?? '' })}
	subtitle={t('ticketsync.description')}
	status={form.status.message}
	statusTone={form.status.state === 'error' ? 'error' : 'neutral'}
	wide
	class="ticketsync-sheet"
	{onclose}
>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		<FormSection title={t('ticketsync.section_connection')}>
			<Field id="ts-name" label={tf('webhooks.name', 'Name')} error={form.errors.name} width="host">
				{#snippet children(f)}
					<Input {...f} maxlength={100} required autocomplete="off" bind:value={form.values.name} />
				{/snippet}
			</Field>
			<Field
				id="ts-url"
				label={t('ticketsync.url')}
				hint={plainHttp(form.values.url) ? t('ticketsync.url_http_hint') : t('ticketsync.url_hint')}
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
						placeholder={URL_EXAMPLE}
						bind:value={form.values.url}
					/>
				{/snippet}
			</Field>
			<Field
				id="ts-token"
				label={t('ticketsync.api_token')}
				hint={connection?.secrets?.api_token
					? t('ticketsync.api_token_masked')
					: t('ticketsync.api_token_hint')}
				error={form.errors.api_token}
			>
				{#snippet children(f)}
					<Input
						{...f}
						type="password"
						class="mono"
						maxlength={4096}
						autocomplete="off"
						spellcheck={false}
						onfocus={(e) => {
							if (e.currentTarget.value === MASK) e.currentTarget.select();
						}}
						bind:value={form.values.api_token}
					/>
				{/snippet}
			</Field>
			<Switch id="ts-tls" label={t('ticketsync.tls_verify')} bind:checked={form.values.tls_verify} />
			<Switch id="ts-enabled" label={t('ticketsync.enabled')} bind:checked={form.values.enabled} />
		</FormSection>

		<ScopeFields
			idPrefix="ticketsync"
			bind:scopeType={form.values.scope_type}
			bind:scopeId={form.values.scope_id}
			{orgs}
			{groups}
			listErrors={scopeErrors}
			onretry={onscopesretry}
			error={form.errors.scope_id}
		/>

		<FormSection title={t('ticketsync.section_zammad')}>
			{#if !creating}
				<div class="section-tools">
					<Button
						size="sm"
						icon={ICONS.send}
						disabled={testing || running || discovering}
						busy={testing}
						onclick={() => void doTest()}>{t('ticketsync.action_test')}</Button
					>
					<Button
						size="sm"
						icon={ICONS.refresh}
						disabled={testing || running || discovering}
						busy={running}
						onclick={() => void doRun()}>{t('ticketsync.action_run')}</Button
					>
					<Button
						size="sm"
						icon={ICONS.download}
						disabled={testing || running || discovering}
						busy={discovering}
						onclick={() => void doDiscover()}>{t('ticketsync.discover')}</Button
					>
					{#if onlog}
						<Button size="sm" icon={ICONS.history} onclick={onlog}>{t('ticketsync.action_log')}</Button>
					{/if}
				</div>
				{#if actionStatus}
					<FormStatus message={actionStatus.message} tone={actionStatus.tone} />
				{/if}
			{/if}

			<Field
				id="ts-group"
				label={t('ticketsync.group')}
				hint={t('ticketsync.group_hint')}
				error={form.errors.group}
				width="host"
			>
				{#snippet children(f)}
					<Input
						{...f}
						maxlength={120}
						list={discovered?.groups.length ? `${uid}-groups` : undefined}
						autocomplete="off"
						bind:value={form.values.group}
					/>
				{/snippet}
			</Field>
			{#if discovered?.groups.length}
				<datalist id="{uid}-groups">
					{#each discovered.groups as g (g.id)}
						<option value={g.name}></option>
					{/each}
				</datalist>
			{/if}
			{#if discovered?.states.length}
				<datalist id="{uid}-states">
					{#each discovered.states as st (st.id)}
						<option value={st.name}></option>
					{/each}
				</datalist>
			{/if}
			{#if discovered?.priorities.length}
				<datalist id="{uid}-priorities">
					{#each discovered.priorities as pr (pr.id)}
						<option value={pr.name}></option>
					{/each}
				</datalist>
			{/if}
			{#if discovered?.agents.length}
				<datalist id="{uid}-agents">
					{#each discovered.agents as ag (ag.id)}
						<option value={ag.email}>{ag.name}</option>
					{/each}
				</datalist>
			{/if}

			<Field
				id="ts-default-customer"
				label={t('ticketsync.default_customer')}
				hint={t('ticketsync.default_customer_hint')}
				error={form.errors.default_customer}
				width="host"
			>
				{#snippet children(f)}
					<Input
						{...f}
						type="email"
						autocomplete="off"
						placeholder={EMAIL_EXAMPLE}
						bind:value={form.values.default_customer}
					/>
				{/snippet}
			</Field>
			<Field
				id="ts-link-field"
				label={t('ticketsync.link_field')}
				hint={t('ticketsync.link_field_hint')}
				error={form.errors.link_field}
				width="host"
			>
				{#snippet children(f)}
					<Input
						{...f}
						class="mono"
						maxlength={64}
						autocomplete="off"
						spellcheck={false}
						bind:value={form.values.link_field}
					/>
				{/snippet}
			</Field>
			<Field
				id="ts-poll"
				label={t('ticketsync.poll_interval')}
				hint={pollsOff(form.values.poll_interval_seconds)
					? t('ticketsync.poll_off_hint')
					: t('ticketsync.poll_interval_hint')}
				error={form.errors.poll_interval_seconds}
				width="short"
			>
				{#snippet children(f)}
					<Input {...f} type="number" min="0" max="86400" bind:value={form.values.poll_interval_seconds} />
				{/snippet}
			</Field>
			<Checkbox
				id="ts-attachments"
				label={t('ticketsync.sync_attachments')}
				bind:checked={form.values.sync_attachments}
			/>
			{#if form.values.scope_type}
				<p class="section-hint">{t('ticketsync.import_scope')}</p>
			{:else}
				<Checkbox
					id="ts-import-new"
					label={t('ticketsync.import_new')}
					bind:checked={form.values.import_new}
				/>
			{/if}
		</FormSection>

		<FormSection title={t('ticketsync.section_mapping')}>
			<Field id="ts-internal-notes" label={t('ticketsync.internal_notes')} width="host">
				{#snippet children(f)}
					<Select {...f} options={internalOptions} bind:value={form.values.internal_notes} />
				{/snippet}
			</Field>

			<div class="map-block">
				<h4 class="map-title">{t('ticketsync.status_to_remote')}</h4>
				<div class="map-grid">
					{#each LOCAL_STATUSES as st (st)}
						<Field id="ts-st-out-{st}" label={t(`tickets.status_${st}`)}>
							{#snippet children(f)}
								<Input
									{...f}
									list={discovered?.states.length ? `${uid}-states` : undefined}
									autocomplete="off"
									bind:value={form.values.status_to_remote[st]}
								/>
							{/snippet}
						</Field>
					{/each}
				</div>
			</div>

			<div class="map-block">
				<h4 class="map-title">{t('ticketsync.status_from_remote')}</h4>
				{#each form.values.status_from_remote as row, i (i)}
					<div class="map-row">
						<Input
							aria-label={t('ticketsync.status_from_remote')}
							list={discovered?.states.length ? `${uid}-states` : undefined}
							placeholder={STATE_EXAMPLE}
							autocomplete="off"
							bind:value={row.key}
						/>
						<Select aria-label={t('tickets.status')} options={localStatusOptions} bind:value={row.value} />
						<IconButton icon={ICONS.delete} label={t('actions.delete')} onclick={() => removeStatusRow(i)} />
					</div>
				{/each}
				<Button flush size="sm" icon={ICONS.add} onclick={addStatusRow}>{t('ticketsync.assignee_add')}</Button
				>
			</div>

			<div class="map-block">
				<h4 class="map-title">{t('ticketsync.priority_to_remote')}</h4>
				<div class="map-grid">
					{#each LOCAL_PRIORITIES as pr (pr)}
						<Field id="ts-pr-out-{pr}" label={t(`tickets.priority_${pr}`)}>
							{#snippet children(f)}
								<Input
									{...f}
									list={discovered?.priorities.length ? `${uid}-priorities` : undefined}
									autocomplete="off"
									bind:value={form.values.priority_to_remote[pr]}
								/>
							{/snippet}
						</Field>
					{/each}
				</div>
			</div>

			<div class="map-block">
				<h4 class="map-title">{t('ticketsync.priority_from_remote')}</h4>
				{#each form.values.priority_from_remote as row, i (i)}
					<div class="map-row">
						<Input
							aria-label={t('ticketsync.priority_from_remote')}
							list={discovered?.priorities.length ? `${uid}-priorities` : undefined}
							placeholder={PRIORITY_EXAMPLE}
							autocomplete="off"
							bind:value={row.key}
						/>
						<Select
							aria-label={t('tickets.priority')}
							options={localPriorityOptions}
							bind:value={row.value}
						/>
						<IconButton
							icon={ICONS.delete}
							label={t('actions.delete')}
							onclick={() => removePriorityRow(i)}
						/>
					</div>
				{/each}
				<Button flush size="sm" icon={ICONS.add} onclick={addPriorityRow}
					>{t('ticketsync.assignee_add')}</Button
				>
			</div>

			<Checkbox
				id="ts-match-email"
				label={t('ticketsync.match_by_email')}
				bind:checked={form.values.match_assignee_by_email}
			/>

			<div class="map-block">
				<h4 class="map-title">{t('ticketsync.assignee_map')}</h4>
				{#each form.values.assignee_rows as row, i (i)}
					<div class="map-row">
						<Input
							aria-label={t('ticketsync.assignee_user')}
							placeholder={t('ticketsync.assignee_user')}
							autocomplete="off"
							bind:value={row.key}
						/>
						<Input
							aria-label={t('ticketsync.assignee_remote')}
							placeholder={t('ticketsync.assignee_remote')}
							list={discovered?.agents.length ? `${uid}-agents` : undefined}
							autocomplete="off"
							bind:value={row.value}
						/>
						<IconButton
							icon={ICONS.delete}
							label={t('actions.delete')}
							onclick={() => removeAssigneeRow(i)}
						/>
					</div>
				{/each}
				<Button flush size="sm" icon={ICONS.add} onclick={addAssigneeRow}
					>{t('ticketsync.assignee_add')}</Button
				>
			</div>
		</FormSection>

		<FormSection title={t('ticketsync.section_webhook')}>
			{#if !creating && connection}
				<Field id="ts-webhook-url" label={t('ticketsync.webhook_url')}>
					<ValueField value={connection.webhook_url} label={t('ticketsync.webhook_url')} />
				</Field>
				<p class="section-hint">{t('ticketsync.webhook_steps')}</p>
				{#if onrotate}
					<div>
						<Button size="sm" icon={ICONS.password} onclick={onrotate}>{t('ticketsync.action_rotate')}</Button
						>
					</div>
				{/if}
			{:else}
				<p class="section-hint">{t('ticketsync.webhook_steps')}</p>
			{/if}
		</FormSection>
	</form>

	{#snippet footer()}
		{#if !creating && ondelete}
			<Button class="sheet-footer-start" variant="danger-quiet" icon={ICONS.delete} onclick={ondelete}
				>{t('actions.delete')}</Button
			>
		{:else}
			<Button class="sheet-footer-start" onclick={onclose}>{t('actions.cancel')}</Button>
		{/if}
		{#if !creating}
			<Button onclick={onclose}>{t('actions.close')}</Button>
		{/if}
		<Button variant="primary" type="submit" form={form.id} busy={form.busy}
			>{creating ? t('ticketsync.add') : t('actions.save')}</Button
		>
	{/snippet}
</Sheet>

<style>
	form :global(.form-input.mono) {
		font-family: var(--mono);
	}
	.section-tools {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
	.section-hint {
		margin: 0;
		max-width: var(--measure);
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.map-block {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
	}
	.map-title {
		margin: 0;
		font-size: var(--text-sm);
		font-weight: var(--strong);
		color: var(--text-muted);
	}
	.map-grid {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
		gap: var(--space-2) var(--space-3);
	}
	.map-row {
		display: grid;
		grid-template-columns: minmax(8rem, 1fr) minmax(8rem, 1fr) auto;
		gap: var(--space-2);
		align-items: center;
	}
</style>
