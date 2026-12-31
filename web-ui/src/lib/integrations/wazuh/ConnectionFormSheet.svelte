<script lang="ts">
	import { tick, untrack } from 'svelte';
	import { ApiError } from '#lib/api/client.ts';
	import {
		createConnection,
		getAgentCoverage,
		getConnection,
		setupConnection,
		updateConnection,
		type Connection,
		type OrganizationScope,
		type SetupResult
	} from '#lib/api/wazuh.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import ChoiceList from '#lib/ui/ChoiceList.svelte';
	import Disclosure from '#lib/ui/Disclosure.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import Textarea from '#lib/ui/Textarea.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import { Cancelled, createForm, FormError } from '#lib/ui/form.svelte.ts';
	import LoginFields from './LoginFields.svelte';
	import RoleDetails from './RoleDetails.svelte';
	import SetupSteps from './SetupSteps.svelte';
	import {
		addressChanged,
		adminErrors,
		connectionBody,
		connectionErrors,
		connectionForm,
		emptyLogins,
		fieldForError,
		loginBody,
		ownsObjects,
		sides,
		type UserMethod
	} from './forms.ts';

	let {
		original,
		organizations,
		serverWide,
		onclose,
		onopen,
		onchange
	}: {
		original: Connection | null;
		organizations: OrganizationScope[];
		// The account may make connections of the server and make the
		// server-wide choices (the group, the whole manager, an indexer
		// login on a one-group connection)
		serverWide: boolean;
		onclose: () => void;
		onopen: (id: string) => void;
		onchange: () => void;
	} = $props();

	let connection = $state.raw(untrack(() => original));
	let method = $state<UserMethod>('manual');
	let rolesOpen = $state(false);
	let setup = $state.raw<SetupResult>();
	let setupReport = $state<HTMLDivElement>();
	let conflict = $state<'busy' | 'changed' | null>(null);
	let refreshing = $state(false);
	let refreshError = $state('');

	const valuesFor = (current: Connection | null) => ({
		...connectionForm(current, serverWide, organizations[0]?.id ?? ''),
		admin_api_user: '',
		admin_api_password: '',
		admin_indexer_user: '',
		admin_indexer_password: ''
	});

	const form = createForm({
		initial: untrack(() => valuesFor(connection)),
		validate: (values) => {
			const errors = Object.fromEntries(
				Object.entries(connectionErrors(values, connection, method)).map(([field, key]) => [field, t(key)])
			);
			if (method === 'setup') {
				const logins = adminFor(values);
				for (const [field, key] of Object.entries(
					adminErrors(logins, !!values.indexer_url.trim(), connection ? 'repair' : 'create')
				)) {
					errors[`admin_${field}`] = t(key);
				}
			}
			return errors;
		},
		submit: async (values) => {
			conflict = null;
			setup = undefined;
			const body = connectionBody(values, connection, method);
			try {
				if (!connection) connection = await createConnection(body);
				else if (Object.keys(body).length) {
					if (
						addressChanged(values, connection, 'api') &&
						(await getAgentCoverage(connection.id)).has_agent_data &&
						!(await confirm({
							title: t('wazuh_agents.api_change_title'),
							message: t('wazuh_agents.reset_agents_help'),
							confirmLabel: t('actions.save'),
							danger: true
						}))
					)
						throw new Cancelled();
					connection = await updateConnection(connection.id, body);
				}
				onchange();
			} catch (error) {
				if (error instanceof Cancelled) throw error;
				clearAdmin();
				throw refused(error, values);
			}
			if (method === 'manual') {
				onopen(connection.id);
				return;
			}
			try {
				setup = await setupConnection(connection.id, loginBody(adminFor(values), !!connection.indexer_url));
			} catch (error) {
				throw refused(error, values, true);
			} finally {
				clearAdmin();
				onchange();
			}
			await tick();
			setupReport?.focus();
			// A partial setup can already have replaced one of the logins.
			try {
				connection = await getConnection(connection.id);
			} catch (error) {
				refreshError = error instanceof Error ? error.message : t('errors.server_error');
			}
			return valuesFor(connection);
		}
	});

	function adminFor(values: ReturnType<typeof valuesFor>) {
		return {
			api_user: values.admin_api_user,
			api_password: values.admin_api_password,
			indexer_user: values.admin_indexer_user,
			indexer_password: values.admin_indexer_password
		};
	}

	function clearAdmin() {
		for (const field of Object.keys(emptyLogins) as (keyof typeof emptyLogins)[]) {
			form.values[`admin_${field}`] = '';
		}
	}

	function refused(error: unknown, values: ReturnType<typeof valuesFor>, duringSetup = false) {
		const message = error instanceof Error ? error.message : t('errors.server_error');
		if (error instanceof ApiError && (error.code === 'busy' || error.code === 'changed'))
			conflict = error.code;
		const field = fieldForError(error, values);
		const input = duringSetup && field && Object.hasOwn(emptyLogins, field) ? `admin_${field}` : field;
		return new FormError(message, input);
	}

	async function reload() {
		if (!connection) return;
		refreshing = true;
		refreshError = '';
		try {
			const current = await getConnection(connection.id);
			connection = current;
			form.reset(valuesFor(current));
			conflict = null;
			onchange();
		} catch (error) {
			refreshError = error instanceof Error ? error.message : t('errors.server_error');
		} finally {
			refreshing = false;
		}
	}

	const hasIndexer = $derived(!!form.values.indexer_url.trim());
	const orgName = $derived(
		organizations.find((org) => org.id === connection?.org_id)?.name ?? connection?.org_id ?? ''
	);
	const locked = $derived(form.busy || refreshing || !!connection?.setup_running || conflict !== null);
	const scopeOptions = $derived([
		...(serverWide ? [{ value: 'server' as const, label: t('recordings.scope_server') }] : []),
		{ value: 'organization' as const, label: t('recordings.scope_org'), disabled: !organizations.length }
	]);
	// An organization's connection on a Wazuh it may share keeps the
	// indexer login with the provider: only a server-wide account gives it
	const indexerOpen = $derived(
		serverWide || form.values.scope !== 'organization' || !!connection?.whole_manager
	);
	const shownSides = $derived(indexerOpen ? sides : sides.filter((side) => side === 'api'));
</script>

<Sheet
	wide
	title={original ? t('auditforward.sheet_edit', { name: original.name }) : t('wazuh.add')}
	blocking={form.busy}
	status={form.status.state === 'error' ? form.status.message : undefined}
	statusTone="error"
	{onclose}
>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		{#if conflict || connection?.setup_running || refreshError}
			<Notice
				tone={refreshError ? 'danger' : 'warning'}
				message={refreshError || t(conflict === 'changed' ? 'wazuh.changed_help' : 'wazuh.busy_help')}
			/>
			<div class="commands">
				<Button flush busy={refreshing} onclick={reload}>{t('wazuh.reload')}</Button>
			</div>
		{/if}
		{#if setup}
			<div class="setup-result" bind:this={setupReport} tabindex="-1" aria-live="polite">
				<FormSection title={t('wazuh.setup_result')}>
					<Notice
						tone={setup.ok ? 'ok' : 'danger'}
						lang={setup.error ? 'en' : undefined}
						message={setup.error || t(setup.ok ? 'wazuh.setup_ok' : 'wazuh.setup_failed')}
					/>
					{#if setup.collision}<p class="note">{t('wazuh.collision_help')}</p>{/if}
					<SetupSteps steps={setup.steps} />
				</FormSection>
			</div>
		{/if}
		<fieldset class="fields" disabled={locked}>
			<legend class="sr-only">{t('wazuh.connection_settings')}</legend>
			<Field label={t('auditforward.name')} error={form.errors.name}>
				{#snippet children(field)}
					<Input {...field} required maxlength={100} bind:value={form.values.name} autocomplete="off" />
				{/snippet}
			</Field>
			{#if connection}
				<p class="scope">
					<strong>{t('wazuh.scope')}</strong>
					{connection.scope === 'server' ? t('recordings.scope_server') : orgName}
				</p>
				<p class="note scope-note">{t('wazuh.scope_fixed')}</p>
			{:else}
				<Field label={t('wazuh.scope')} hint={t('wazuh.scope_fixed')} error={form.errors.scope}>
					{#snippet children(field)}
						<Select {...field} options={scopeOptions} bind:value={form.values.scope} />
					{/snippet}
				</Field>
				{#if form.values.scope === 'organization'}
					<Field label={t('recordings.scope_org')} error={form.errors.org_id}>
						{#snippet children(field)}
							<Select
								{...field}
								options={[
									{ value: '', label: t('wazuh.choose_organization'), disabled: true },
									...organizations.map((org) => ({ label: org.name, value: org.id }))
								]}
								bind:value={form.values.org_id}
							/>
						{/snippet}
					</Field>
				{/if}
			{/if}

			{#if form.values.scope === 'organization' && serverWide}
				<ChoiceList
					label={t('wazuh.manager_use')}
					value={form.values.whole_manager ? 'whole' : 'group'}
					onchange={(value) => (form.values.whole_manager = value === 'whole')}
					choices={[
						{
							value: 'group',
							title: t('wazuh.manager_use_group'),
							description: t('wazuh.manager_use_group_help')
						},
						{
							value: 'whole',
							title: t('wazuh.manager_use_whole'),
							description: t('wazuh.manager_use_whole_help')
						}
					]}
				/>
			{/if}
			{#each shownSides as side (side)}
				{@const key = `${side}_url` as const}
				{@const changed = addressChanged(form.values, connection, side)}
				<Field
					label={t(`wazuh.${side}_address`)}
					hint={changed && connection && !ownsObjects(connection, side) && form.values[key].trim()
						? t('wazuh.address_login_hint')
						: side === 'indexer'
							? t('wazuh.indexer_optional')
							: undefined}
					error={form.errors[key]}
				>
					{#snippet children(field)}
						<Input
							{...field}
							type="url"
							required={side === 'api'}
							disabled={!indexerOpen && !!connection?.indexer_url}
							maxlength={500}
							autocomplete="off"
							spellcheck={false}
							bind:value={form.values[key]}
						/>
					{/snippet}
				</Field>
			{/each}
			{#if !indexerOpen}<p class="note indexer-note">{t('api_errors.wazuh_indexer_server_only')}</p>{/if}
			<Field label={t('wazuh.dashboard_address')} error={form.errors.dashboard_url}>
				{#snippet children(field)}
					<Input
						{...field}
						type="url"
						maxlength={500}
						autocomplete="off"
						spellcheck={false}
						bind:value={form.values.dashboard_url}
					/>
				{/snippet}
			</Field>
			<Field label={t('auditforward.ca_pem')} hint={t('wazuh.ca_hint')} error={form.errors.ca_certs}>
				{#snippet children(field)}
					<Textarea {...field} rows={3} class="mono" spellcheck={false} bind:value={form.values.ca_certs} />
				{/snippet}
			</Field>
			<Field label={t('wazuh.connection_budget')} error={form.errors.request_budget_count}>
				{#snippet children(field)}
					<Input {...field} width="short" inputmode="numeric" bind:value={form.values.request_budget_count} />
				{/snippet}
			</Field>

			<FormSection title={t('wazuh.users')}>
				<ChoiceList
					label={t('wazuh.users')}
					value={method}
					onchange={(value) => {
						method = value;
						if (value === 'manual') clearAdmin();
						else {
							form.values.api_password = '';
							form.values.indexer_password = '';
						}
						form.clearErrors();
					}}
					choices={[
						{ value: 'manual', title: t('wazuh.manual_choice') },
						{ value: 'setup', title: t('wazuh.setup_choice'), description: t('wazuh.admin_once') }
					]}
				/>
				{#each shownSides as side (side)}
					{#if side === 'api' || hasIndexer}
						{#if method === 'manual'}
							{@const user = `${side}_user` as const}
							{@const password = `${side}_password` as const}
							<LoginFields
								{side}
								bind:user={form.values[user]}
								bind:password={form.values[password]}
								userError={form.errors[user]}
								passwordError={form.errors[password]}
								stored={!!connection?.[password]}
							/>
						{:else}
							{@const user = `admin_${side}_user` as const}
							{@const password = `admin_${side}_password` as const}
							<LoginFields
								{side}
								admin
								bind:user={form.values[user]}
								bind:password={form.values[password]}
								userError={form.errors[user]}
								passwordError={form.errors[password]}
							/>
						{/if}
					{/if}
				{/each}
				{#if method === 'manual'}
					<Disclosure title={t('wazuh.required_roles')} level={4} bind:open={rolesOpen}>
						{#if rolesOpen}
							{#if !connection && form.values.scope === 'organization' && !form.values.whole_manager}
								<p class="note">{t('wazuh.role_narrowed_after_save')}</p>
							{/if}
							<RoleDetails connectionID={connection?.id} />
						{/if}
					</Disclosure>
				{/if}
			</FormSection>
		</fieldset>
	</form>

	{#snippet footer()}
		<Button class="sheet-footer-start" onclick={onclose} disabled={form.busy}
			>{t(setup ? 'actions.close' : 'actions.cancel')}</Button
		>
		{#if setup && connection}
			<Button onclick={() => connection && onopen(connection.id)} disabled={form.busy}
				>{t('wazuh.open_connection')}</Button
			>
		{/if}
		<Button variant="primary" type="submit" form={form.id} busy={form.busy} disabled={locked && !form.busy}>
			{t(method === 'setup' ? 'wazuh.run_setup' : 'actions.save')}
		</Button>
	{/snippet}
</Sheet>

<style>
	.fields {
		min-width: 0;
		margin: 0;
		padding: 0;
		border: 0;
	}
	.commands,
	.setup-result,
	.scope-note {
		margin-block: var(--space-3);
	}
	.note {
		color: var(--text-muted);
		overflow-wrap: anywhere;
	}
	.scope {
		margin: 0;
		overflow-wrap: anywhere;
	}
	.scope-note {
		margin-block-start: var(--space-1);
	}
	.indexer-note {
		margin-block: var(--space-2) var(--space-4);
	}
</style>
