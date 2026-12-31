<!--
  Add or edit a SIEM target (server.config): name; the address as
  transport (TLS first, the default), host and port; the format, framing
  and header; the
  events in groups (Audit log, Sign-ins, Other events; a new target gets
  the audit log and every sign-in); under More the facility, app name,
  host name and, for TLS only, the CA certificates and the certificate's
  name. A new target is POST /api/integrations/targets, a change PATCH
  with the fields that changed. A refusal of the server (400, code
  invalid_<field>) is marked on its field, or goes in the status line.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { ApiError } from '#lib/api/client.ts';
	import { createSyslogTarget, updateSyslogTarget, type SyslogTarget } from '#lib/api/forwarding.ts';
	import { listEventTypes } from '#lib/api/integrations.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import {
		AUDIT_EVENT,
		DEFAULT_PORT,
		FACILITY_NAMES,
		SCHEMES,
		SIGNIN_EVENTS,
		createBody,
		facilityLabel,
		fieldOfCode,
		formErrors,
		formFor,
		otherEvents,
		patchBody,
		portForScheme,
		splitPasted,
		type Format,
		type Framing,
		type Header,
		type Scheme
	} from '#lib/people/forwarding.ts';
	import ForwardedEventPicker from '#lib/integrations/ForwardedEventPicker.svelte';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import Disclosure from '#lib/ui/Disclosure.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import ShowWhen from '#lib/ui/ShowWhen.svelte';
	import Textarea from '#lib/ui/Textarea.svelte';
	import { FormError, createForm } from '#lib/ui/form.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';

	let {
		target,
		onclose,
		onsaved
	}: { target: SyslogTarget | null; onclose: () => void; onsaved: () => void } = $props();

	const uid = $props.id();
	const tlsId = `${uid}-tls-fields`;

	/** The other event types the server offers; until they load, the ones the target has */
	let others = $state.raw<string[]>(untrack(() => otherEvents(target?.events ?? [])));
	$effect(() => {
		untrack(() => {
			listEventTypes()
				.then((all) => {
					const offered = otherEvents(all);
					// A type the target has that this server no longer lists stays visible
					others = [...offered, ...otherEvents(target?.events ?? []).filter((e) => !offered.includes(e))];
				})
				.catch(() => {});
		});
	});

	const form = createForm({
		initial: untrack(() => formFor(target)),
		validate: (v) => {
			const e = formErrors(v);
			return Object.fromEntries(Object.entries(e).map(([k, key]) => [k, key ? t(key) : undefined]));
		},
		submit: async (v) => {
			let saved: SyslogTarget;
			try {
				if (target) {
					const body = patchBody(target, v);
					if (!Object.keys(body).length) {
						onclose();
						return;
					}
					saved = await updateSyslogTarget(target.id, body);
				} else {
					saved = await createSyslogTarget(createBody(v));
				}
			} catch (err) {
				const field = err instanceof ApiError ? fieldOfCode(err.code) : null;
				const reason = err instanceof Error && err.message ? err.message : t('auditforward.request_failed');
				if (field) throw new FormError(reason, field);
				throw new FormError(t('auditforward.save_failed', { reason }));
			}
			toast.success(
				target ? t('auditforward.saved', { name: saved.name }) : t('auditforward.added', { name: saved.name })
			);
			onsaved();
		}
	});

	function setScheme(next: Scheme) {
		form.values.port = portForScheme(form.values.port, form.values.scheme, next);
		form.values.scheme = next;
	}

	/** A whole address pasted into Host fills transport, host and port */
	function cleanHost() {
		const a = splitPasted(form.values.host);
		if (a) {
			form.values.scheme = a.scheme;
			form.values.host = a.host;
			form.values.port = String(a.port ?? DEFAULT_PORT[a.scheme]);
		} else form.values.host = form.values.host.trim();
	}

	const schemeOptions = $derived(SCHEMES.map((s) => ({ value: s, label: t(`auditforward.scheme_${s}`) })));
	const formatOptions = $derived<{ value: Format; label: string }[]>([
		{ value: 'json', label: t('auditforward.format_json_long') },
		{ value: 'cef', label: t('auditforward.format_cef_long') }
	]);
	const framingOptions = $derived<{ value: Framing; label: string }[]>([
		{ value: 'octet', label: t('auditforward.framing_octet') },
		{ value: 'newline', label: t('auditforward.framing_newline') }
	]);
	const headerOptions: { value: Header; label: string }[] = [
		{ value: 'rfc5424', label: 'RFC 5424' },
		{ value: 'rfc3164', label: 'RFC 3164' }
	];
	const facilityOptions = FACILITY_NAMES.map((_, n) => ({ value: n, label: facilityLabel(n) }));

	/** More opens by itself when a setting in it differs from its default */
	const moreOpen = untrack(
		() =>
			form.values.facility !== 13 ||
			form.values.appName !== 'neodesk' ||
			form.values.hostname !== '' ||
			form.values.caPem !== '' ||
			form.values.tlsServerName !== ''
	);
</script>

<Sheet
	title={target ? t('auditforward.sheet_edit', { name: target.name }) : t('auditforward.sheet_add')}
	subtitle={t('auditforward.sheet_desc')}
	status={form.status.state === 'saving' ? t('auditforward.saving') : form.status.message}
	statusTone={form.status.state === 'error' ? 'error' : 'neutral'}
	{onclose}
>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		<Field
			label={t('auditforward.name')}
			hint={t('auditforward.name_hint')}
			error={form.errors.name}
			required
		>
			{#snippet children(f)}
				<Input {...f} width="host" maxlength={80} autocomplete="off" bind:value={form.values.name} />
			{/snippet}
		</Field>

		<FormSection title={t('auditforward.section_address')}>
			<Field label={t('auditforward.scheme')}>
				{#snippet children(f)}
					<Select
						{...f}
						width="medium"
						options={schemeOptions}
						aria-controls={tlsId}
						bind:value={() => form.values.scheme, (v) => setScheme(v)}
					/>
				{/snippet}
			</Field>
			<Field
				label={t('auditforward.host')}
				hint={t('auditforward.host_hint')}
				error={form.errors.host}
				required
			>
				{#snippet children(f)}
					<Input
						{...f}
						width="host"
						class="mono"
						autocapitalize="off"
						autocomplete="off"
						spellcheck={false}
						bind:value={form.values.host}
						onblur={cleanHost}
					/>
				{/snippet}
			</Field>
			<Field
				label={t('auditforward.port')}
				hint={t('auditforward.port_hint', { port: DEFAULT_PORT[form.values.scheme] })}
				error={form.errors.port}
				width="short"
			>
				{#snippet children(f)}
					<Input {...f} width="short" inputmode="numeric" autocomplete="off" bind:value={form.values.port} />
				{/snippet}
			</Field>
			{#if form.values.scheme === 'udp'}
				<Notice tone="warning" message={t('auditforward.udp_note')} />
			{/if}
			<Field label={t('auditforward.format')} hint={t('auditforward.format_hint')}>
				{#snippet children(f)}
					<Select {...f} width="medium" options={formatOptions} bind:value={form.values.format} />
				{/snippet}
			</Field>
			{#if form.values.scheme !== 'udp'}
				<Field label={t('auditforward.framing')} hint={t('auditforward.framing_hint')}>
					{#snippet children(f)}
						<Select {...f} width="medium" options={framingOptions} bind:value={form.values.framing} />
					{/snippet}
				</Field>
			{/if}
			<Field label={t('auditforward.header')} hint={t('auditforward.header_hint')}>
				{#snippet children(f)}
					<Select {...f} width="medium" options={headerOptions} bind:value={form.values.header} />
				{/snippet}
			</Field>
		</FormSection>

		<FormSection title={t('auditforward.section_events')}>
			<p class="note">{t('auditforward.order_note')}</p>
			<ForwardedEventPicker
				events={[AUDIT_EVENT, ...SIGNIN_EVENTS, ...others]}
				bind:selected={form.values.events}
				error={form.errors.events}
			/>
			<Checkbox
				label={t('webhooks.file_names')}
				hint={t('webhooks.file_names_hint')}
				bind:checked={form.values.fileNames}
			/>
		</FormSection>

		<Disclosure title={t('auditforward.more')} level={3} open={moreOpen}>
			<div class="more">
				<Field label={t('auditforward.facility')} hint={t('auditforward.facility_hint')}>
					{#snippet children(f)}
						<Select {...f} width="medium" options={facilityOptions} bind:value={form.values.facility} />
					{/snippet}
				</Field>
				<Field
					label={t('auditforward.app_name')}
					hint={t('auditforward.app_name_hint')}
					error={form.errors.appName}
					width="medium"
				>
					{#snippet children(f)}
						<Input
							{...f}
							width="medium"
							class="mono"
							maxlength={48}
							autocomplete="off"
							spellcheck={false}
							bind:value={form.values.appName}
						/>
					{/snippet}
				</Field>
				<Field
					label={t('auditforward.hostname')}
					hint={t('auditforward.hostname_hint')}
					error={form.errors.hostname}
				>
					{#snippet children(f)}
						<Input
							{...f}
							width="host"
							class="mono"
							maxlength={255}
							autocomplete="off"
							spellcheck={false}
							bind:value={form.values.hostname}
						/>
					{/snippet}
				</Field>
				<ShowWhen id={tlsId} when={form.values.scheme === 'tls'}>
					<Field
						label={t('auditforward.ca_pem')}
						hint={t('auditforward.ca_pem_hint')}
						error={form.errors.caPem}
					>
						{#snippet children(f)}
							<Textarea {...f} class="mono" rows={5} spellcheck={false} bind:value={form.values.caPem} />
						{/snippet}
					</Field>
					<Field label={t('auditforward.tls_server_name')} hint={t('auditforward.tls_server_name_hint')}>
						{#snippet children(f)}
							<Input
								{...f}
								width="host"
								class="mono"
								autocomplete="off"
								spellcheck={false}
								bind:value={form.values.tlsServerName}
							/>
						{/snippet}
					</Field>
				</ShowWhen>
			</div>
		</Disclosure>
	</form>
	{#snippet footer()}
		<Button class="sheet-footer-start" onclick={onclose}>{t('actions.cancel')}</Button>
		<Button variant="primary" type="submit" form={form.id} busy={form.busy}
			>{target ? t('actions.save') : t('auditforward.add_target')}</Button
		>
	{/snippet}
</Sheet>

<style>
	.note {
		margin: 0 0 var(--space-3);
		color: var(--text-muted);
	}
	.more {
		padding-top: var(--space-3);
	}
</style>
