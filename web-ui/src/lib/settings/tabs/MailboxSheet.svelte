<!--
  One mailbox of "Tickets by email" in a wide sheet: what it is (name and
  the support address), how the server reaches it over IMAP (host,
  security, port, sign-in, folder, the certificate check) and what its
  mails become (read or not, the confirmation, the new tickets' priority
  and category). The port follows the security while it is still the
  other one's port and nobody typed one. A stored password shows as the
  server's mask; sent back unchanged it keeps that password.

  A saved mailbox also has Test connection and Read now (both use the
  saved settings, so with unsaved changes they ask for a save first),
  Delete with a confirmation, and the log of its newest mails: when, the
  subject with who sent or got it, what became of it (with a link to its
  ticket) and why. A new mailbox stays open after its first save, as the
  saved one.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import {
		createMailbox,
		deleteMailbox,
		IMAP_PORTS,
		mailboxLog,
		MAIL_SECURITIES,
		refusedField,
		runMailbox,
		testMailbox,
		updateMailbox,
		type MailLogEntry,
		type Mailbox,
		type MailboxInput,
		type MailSecurity
	} from '#lib/api/mail-intake.ts';
	import { errorText } from '#lib/util/error-text.ts';
	import { TICKET_CATEGORIES, TICKET_PRIORITIES } from '#lib/api/tickets.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import Button from '#lib/ui/Button.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import States from '#lib/ui/States.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import Table from '#lib/ui/Table.svelte';
	import Time from '#lib/ui/Time.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import { createForm, FormError } from '#lib/ui/form.svelte.ts';
	import type { Column } from '#lib/ui/table.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import { emailProblem } from '../email.ts';
	import { checkText, outcomeText, portFor, reasonText, runText } from '../mail-intake.ts';

	interface Props {
		/** null: a new mailbox */
		mailbox: Mailbox | null;
		onclose: () => void;
		/** Saved: the mailbox as the server answered it */
		onchanged: (m: Mailbox) => void;
		ondeleted: () => void;
	}

	let { mailbox, onclose, onchanged, ondeleted }: Props = $props();

	const uid = $props.id();
	const saved = $derived(mailbox !== null);

	function valuesOf(m: Mailbox | null) {
		return {
			name: m?.name ?? '',
			address: m?.address ?? '',
			host: m?.host ?? '',
			security: (m?.security ?? 'tls') as MailSecurity,
			port: String(m?.port ?? IMAP_PORTS.tls),
			username: m?.username ?? '',
			password: m?.password ?? '',
			folder: m?.folder ?? 'INBOX',
			tls_verify: m?.tls_verify ?? true,
			enabled: m?.enabled ?? true,
			confirm: m?.confirm ?? true,
			priority: m?.priority ?? 'medium',
			category: m?.category ?? 'general'
		};
	}
	type Values = ReturnType<typeof valuesOf>;

	/** Someone typed a port: the security no longer moves it */
	let portTyped = $state(false);
	let action = $state<{ message: string; tone: 'neutral' | 'ok' | 'error' } | null>(null);
	let testing = $state(false);
	let running = $state(false);

	const portOk = (p: string) => /^\d+$/.test(p.trim()) && Number(p) >= 1 && Number(p) <= 65535;
	const required = (field: string) => t('common.field_required', { field });

	function input(v: Values): MailboxInput {
		return {
			name: v.name.trim(),
			address: v.address.trim(),
			host: v.host.trim(),
			port: Number(v.port),
			security: v.security,
			tls_verify: v.tls_verify,
			username: v.username.trim(),
			password: v.password,
			folder: v.folder.trim() || 'INBOX',
			enabled: v.enabled,
			confirm: v.confirm,
			priority: v.priority,
			category: v.category
		};
	}

	const form = createForm({
		initial: untrack(() => valuesOf(mailbox)),
		validate: (v) => ({
			name: v.name.trim() ? undefined : t('common.name_required'),
			address: !v.address.trim() ? required(t('mailintake.address')) : emailProblem(v.address) || undefined,
			host: v.host.trim() ? undefined : required(t('mailintake.host')),
			port: portOk(v.port) ? undefined : t('mailintake.port_invalid'),
			username: v.username.trim() ? undefined : required(t('mailintake.username')),
			password: v.password ? undefined : required(t('mailintake.password'))
		}),
		submit: async (v) => {
			action = null;
			let after: Mailbox;
			try {
				after = mailbox ? await updateMailbox(mailbox.id, input(v)) : await createMailbox(input(v));
			} catch (err) {
				const field = refusedField(err);
				throw new FormError(
					errorText(err, t('errors.server_error')),
					field && field in v ? field : undefined
				);
			}
			toast.success(mailbox ? t('mailintake.saved') : t('mailintake.created'));
			onchanged(after);
			return valuesOf(after);
		}
	});

	function onSecurity() {
		form.values.port = portFor(form.values.security, form.values.port, portTyped);
	}

	/** Test and Read now use what is saved: say so instead of testing something else */
	function needsSave(): boolean {
		if (!form.dirty) return false;
		action = { message: t('mailintake.save_first'), tone: 'error' };
		return true;
	}

	async function test() {
		if (!mailbox || testing || needsSave()) return;
		testing = true;
		action = { message: t('mailintake.testing'), tone: 'neutral' };
		try {
			const c = await testMailbox(mailbox.id);
			action = { message: checkText(c, mailbox.folder), tone: c.ok ? 'ok' : 'error' };
		} catch (err) {
			action = { message: errorText(err, t('mailintake.test_failed')), tone: 'error' };
		} finally {
			testing = false;
		}
	}

	async function run() {
		if (!mailbox || running || needsSave()) return;
		running = true;
		action = { message: t('mailintake.running'), tone: 'neutral' };
		try {
			const r = await runMailbox(mailbox.id);
			action = { message: runText(r), tone: r.ok ? 'ok' : r.busy ? 'neutral' : 'error' };
			void loadLog();
			onchanged(mailbox);
		} catch (err) {
			action = { message: errorText(err, t('mailintake.run_failed')), tone: 'error' };
		} finally {
			running = false;
		}
	}

	async function remove() {
		if (!mailbox) return;
		const yes = await confirm({
			title: t('mailintake.delete_title', { name: mailbox.name }),
			message: t('mailintake.delete_message', { address: mailbox.address }),
			confirmLabel: t('actions.delete'),
			danger: true
		});
		if (!yes) return;
		try {
			await deleteMailbox(mailbox.id);
			toast.success(t('mailintake.deleted'));
			ondeleted();
		} catch (err) {
			action = { message: errorText(err, t('errors.server_error')), tone: 'error' };
		}
	}

	// ── The log ──

	let log = $state.raw<MailLogEntry[]>([]);
	let logLoaded = $state(false);
	let logError = $state('');

	async function loadLog() {
		if (!mailbox) return;
		try {
			log = await mailboxLog(mailbox.id, 100);
			logError = '';
		} catch (err) {
			logError = errorText(err, t('errors.server_error'));
		} finally {
			logLoaded = true;
		}
	}

	$effect(() => {
		void mailbox?.id;
		untrack(() => void loadLog());
	});

	const securityOptions = $derived(
		MAIL_SECURITIES.map((s) => ({ value: s, label: t(`mailintake.security_${s}`) }))
	);
	const priorityOptions = $derived(
		TICKET_PRIORITIES.map((p) => ({ value: p, label: t(`tickets.priority_${p}`) }))
	);
	const categoryOptions = $derived(
		TICKET_CATEGORIES.map((c) => ({ value: c, label: t(`tickets.category_${c}`) }))
	);

	const status = $derived(
		form.status.state === 'saving' || form.status.state === 'error' || !action
			? form.status.message
			: action.message
	);
	const statusTone = $derived(
		form.status.state === 'error'
			? 'error'
			: form.status.state === 'saving' || !action
				? 'neutral'
				: action.tone
	);
</script>

{#snippet whenCell(m: MailLogEntry)}<Time value={m.at} />{/snippet}
<!-- The subject, and under it who sent the mail or who got it -->
{#snippet subjectCell(m: MailLogEntry)}<span class="mi-wrap">{m.subject || t('mailintake.no_subject')}</span
	><span class="mi-who"
		>{t(m.direction === 'out' ? 'mailintake.mail_to' : 'mailintake.mail_from', {
			address: m.address
		})}</span
	>{/snippet}
{#snippet outcomeCell(m: MailLogEntry)}{outcomeText(m)}{#if m.ticket_id > 0}, <a
			href={link(`/tickets?ticket=${m.ticket_id}`)}>#{m.ticket_id}</a
		>{/if}{/snippet}
{#snippet reasonCell(m: MailLogEntry)}<span class="mi-wrap">{reasonText(m)}</span>{/snippet}

<Sheet
	title={mailbox ? mailbox.name : t('mailintake.add')}
	subtitle={mailbox ? mailbox.address : t('mailintake.sheet_note')}
	wide
	class="mailbox-sheet"
	{status}
	{statusTone}
	{onclose}
>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		<FormSection title={t('mailintake.section_mailbox')}>
			<Field label={t('mailintake.name')} hint={t('mailintake.name_hint')} error={form.errors.name} required>
				{#snippet children(f)}
					<Input {...f} maxlength={100} autocomplete="off" bind:value={form.values.name} />
				{/snippet}
			</Field>
			<Field
				label={t('mailintake.address')}
				hint={t('mailintake.address_hint')}
				error={form.errors.address}
				required
			>
				{#snippet children(f)}
					<Input
						{...f}
						type="email"
						inputmode="email"
						spellcheck={false}
						autocomplete="off"
						bind:value={form.values.address}
					/>
				{/snippet}
			</Field>
		</FormSection>

		<FormSection title={t('mailintake.section_server')}>
			<Field label={t('mailintake.host')} hint={t('mailintake.host_hint')} error={form.errors.host} required>
				{#snippet children(f)}
					<Input
						{...f}
						class="mono"
						maxlength={253}
						spellcheck={false}
						autocomplete="off"
						bind:value={form.values.host}
					/>
				{/snippet}
			</Field>
			<div class="pair">
				<Field label={t('mailintake.security')} error={form.errors.security}>
					{#snippet children(f)}
						<Select
							{...f}
							width="medium"
							options={securityOptions}
							bind:value={form.values.security}
							onchange={onSecurity}
						/>
					{/snippet}
				</Field>
				<Field label={t('mailintake.port')} error={form.errors.port}>
					{#snippet children(f)}
						<Input
							{...f}
							describedby="{uid}-port-hint"
							width="short"
							inputmode="numeric"
							bind:value={form.values.port}
							oninput={() => (portTyped = true)}
						/>
					{/snippet}
				</Field>
			</div>
			<p class="hint" id="{uid}-port-hint">{t('mailintake.port_hint')}</p>
			<Field
				label={t('mailintake.username')}
				hint={t('mailintake.username_hint')}
				error={form.errors.username}
				required
			>
				{#snippet children(f)}
					<Input
						{...f}
						maxlength={320}
						spellcheck={false}
						autocomplete="off"
						bind:value={form.values.username}
					/>
				{/snippet}
			</Field>
			<Field
				label={t('mailintake.password')}
				hint={saved ? t('settings.email.pass_hint_masked') : t('mailintake.password_hint')}
				error={form.errors.password}
				required
			>
				{#snippet children(f)}
					<Input {...f} type="password" autocomplete="new-password" bind:value={form.values.password} />
				{/snippet}
			</Field>
			<Field label={t('mailintake.folder')} hint={t('mailintake.folder_hint')} error={form.errors.folder}>
				{#snippet children(f)}
					<Input
						{...f}
						width="medium"
						maxlength={200}
						spellcheck={false}
						autocomplete="off"
						bind:value={form.values.folder}
					/>
				{/snippet}
			</Field>
			<Switch
				label={t('mailintake.tls_verify')}
				hint={t('mailintake.tls_verify_hint')}
				bind:checked={form.values.tls_verify}
			/>
		</FormSection>

		<FormSection title={t('mailintake.section_tickets')}>
			<Switch
				label={t('mailintake.enabled')}
				hint={t('mailintake.enabled_hint')}
				bind:checked={form.values.enabled}
			/>
			<Switch
				label={t('mailintake.confirm')}
				hint={t('mailintake.confirm_hint')}
				bind:checked={form.values.confirm}
			/>
			<div class="pair">
				<Field label={t('tickets.priority')} error={form.errors.priority}>
					{#snippet children(f)}
						<Select {...f} width="medium" options={priorityOptions} bind:value={form.values.priority} />
					{/snippet}
				</Field>
				<Field label={t('tickets.category')} error={form.errors.category}>
					{#snippet children(f)}
						<Select {...f} width="medium" options={categoryOptions} bind:value={form.values.category} />
					{/snippet}
				</Field>
			</div>
			<p class="hint">{t('mailintake.labels_hint')}</p>
		</FormSection>
	</form>

	{#if mailbox}
		<FormSection title={t('mailintake.log_title')} class="mi-log">
			<p class="hint">{t('mailintake.log_note')}</p>
			{#if logError && !logLoaded}
				<States kind="error" message={logError} onretry={() => void loadLog()} />
			{:else}
				<Table
					rows={log}
					key={(m) => m.id}
					label={t('mailintake.log_title')}
					loading={!logLoaded}
					error={logError || null}
					onretry={() => void loadLog()}
					emptyText={t('mailintake.log_empty')}
					columns={[
						{ id: 'at', label: t('mailintake.col_time'), cell: whenCell },
						{ id: 'subject', label: t('mailintake.col_subject'), cell: subjectCell, primary: true },
						{ id: 'outcome', label: t('mailintake.col_outcome'), cell: outcomeCell },
						{ id: 'reason', label: t('mailintake.col_reason'), cell: reasonCell }
					] satisfies Column<MailLogEntry>[]}
				/>
			{/if}
		</FormSection>
	{/if}

	{#snippet footer()}
		<Button class="sheet-footer-start" onclick={onclose}>{t('actions.cancel')}</Button>
		{#if mailbox}
			<Button class="mailbox-delete" variant="danger-quiet" icon={ICONS.delete} onclick={() => void remove()}
				>{t('actions.delete')}</Button
			>
			<Button class="mailbox-test" icon={ICONS.check_now} busy={testing} onclick={() => void test()}
				>{t('mailintake.test')}</Button
			>
			<Button class="mailbox-run" icon={ICONS.run} busy={running} onclick={() => void run()}
				>{t('mailintake.run')}</Button
			>
		{/if}
		<Button class="mailbox-save" variant="primary" type="submit" form={form.id} busy={form.busy}
			>{mailbox ? t('actions.save') : t('mailintake.add')}</Button
		>
	{/snippet}
</Sheet>

<style>
	.pair {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-end;
		gap: var(--space-3);
	}
	.pair > :global(*) {
		margin: 0;
	}
	.hint {
		margin: calc(-1 * var(--space-2)) 0 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	:global(.mi-log) .hint {
		margin: 0 0 var(--space-2);
	}
	.mi-who {
		display: block;
		color: var(--text-muted);
		font-size: var(--text-sm);
		overflow-wrap: anywhere;
	}
	.mi-wrap {
		overflow-wrap: anywhere;
	}
</style>
