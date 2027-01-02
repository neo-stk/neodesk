<!--
  Settings › Single sign-on › SAML (server.config): the identity provider's
  metadata, imported from a URL or a file; the addresses to give the
  identity provider; which attributes name the person and their groups;
  the role map (the same rule as OIDC); the sign-in button's name and icon
  (ButtonIconPicker, as for OIDC); and a test sign-in that shows the
  attributes the identity provider sent, without signing anyone in. SAML
  needs the console at an HTTPS address; the part says so otherwise.
  Its own Save: the identity provider is one record, saved at once.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import {
		getSamlSettings,
		getSamlTest,
		saveSamlSettings,
		SAML_TEST_URL,
		type SamlSave,
		type SamlSettings,
		type SamlTest
	} from '#lib/api/saml.ts';
	import { around } from '#lib/clients/text.ts';
	import { formatBytes, formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Radio from '#lib/ui/Radio.svelte';
	import Select from '#lib/ui/Select.svelte';
	import States from '#lib/ui/States.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import Time from '#lib/ui/Time.svelte';
	import ValueCopy from '#lib/ui/ValueCopy.svelte';
	import type { PickOption } from '#lib/ui/settings/RecordPicker.svelte';
	import { BUTTON_ICON_MAX } from '#lib/util/button-icon.ts';
	import ButtonIconPicker from './ButtonIconPicker.svelte';
	import RoleMapEditor from './RoleMapEditor.svelte';
	import SuperAdminOnly from './SuperAdminOnly.svelte';
	import { formatRoleMap, parseRoleMap, roleMapProblems, type RoleMapRow } from './signin.ts';

	let {
		roles,
		go = (url: string) => location.assign(url)
	}: { roles: readonly PickOption[]; go?: (url: string) => void } = $props();

	let loaded = $state<SamlSettings | null>(null);
	let loadError = $state('');
	let test = $state<SamlTest>(null);
	/** Why the last test's result could not be read */
	let testError = $state('');
	let busy = $state(false);
	let line = $state<{ message: string; tone: 'neutral' | 'ok' | 'error' }>({ message: '', tone: 'neutral' });

	let enabled = $state(false);
	let displayName = $state('');
	let buttonIcon = $state('');
	let iconProblem = $state('');
	let source = $state<'url' | 'file'>('url');
	let metadataUrl = $state('');
	let metadataXml = $state('');
	let fileName = $state('');
	let attrUsername = $state('');
	let attrEmail = $state('');
	let attrName = $state('');
	let attrGroups = $state('');
	let defaultRole = $state('viewer');
	let roleMap = $state<RoleMapRow[]>([]);
	let allowSignup = $state(false);

	const roleValues = $derived(roles.map((r) => String(r.value)));
	const mapProblems = $derived(roleMapProblems(roleMap, roleValues));

	function fill(s: SamlSettings) {
		loaded = s;
		enabled = s.enabled;
		displayName = s.display_name;
		buttonIcon = s.button_icon;
		iconProblem = '';
		metadataUrl = s.metadata_url;
		source = s.metadata_url || !s.idp ? 'url' : 'file';
		metadataXml = '';
		fileName = '';
		attrUsername = s.attr_username;
		attrEmail = s.attr_email;
		attrName = s.attr_name;
		attrGroups = s.attr_groups;
		defaultRole = s.default_role || 'viewer';
		roleMap = parseRoleMap(s.group_role_map);
		allowSignup = s.allow_signup;
	}

	async function load() {
		try {
			fill(await getSamlSettings());
			loadError = '';
			await loadTest();
		} catch (err) {
			loadError = err instanceof Error && err.message ? err.message : t('errors.server_error');
		}
	}

	async function loadTest() {
		try {
			test = await getSamlTest();
			testError = '';
		} catch (err) {
			testError = err instanceof Error && err.message ? err.message : t('errors.server_error');
		}
	}

	$effect(() => {
		untrack(() => void load());
	});

	async function readFile(e: Event) {
		const file = (e.currentTarget as HTMLInputElement).files?.[0];
		if (!file) return;
		fileName = file.name;
		metadataXml = await file.text();
	}

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy || !loaded) return;
		if (mapProblems.some(Boolean)) {
			line = { message: t('settings_ui.fix_marked'), tone: 'error' };
			return;
		}
		const body: SamlSave = {
			enabled,
			display_name: displayName,
			attr_username: attrUsername,
			attr_email: attrEmail,
			attr_name: attrName,
			attr_groups: attrGroups,
			default_role: defaultRole,
			group_role_map: formatRoleMap(roleMap, '|'),
			allow_signup: allowSignup
		};
		// Sent only when it changed: a save keeps what it does not name
		if (buttonIcon !== loaded.button_icon) body.button_icon = buttonIcon;
		if (source === 'file' && metadataXml) body.metadata_xml = metadataXml;
		if (source === 'url' && metadataUrl.trim() && metadataUrl.trim() !== loaded.metadata_url)
			body.metadata_url = metadataUrl.trim();
		busy = true;
		line = { message: '', tone: 'neutral' };
		try {
			await saveSamlSettings(body);
			fill(await getSamlSettings());
			line = { message: t('settings.saml_saved'), tone: 'ok' };
		} catch (err) {
			line = {
				message: err instanceof Error && err.message ? err.message : t('errors.server_error'),
				tone: 'error'
			};
		} finally {
			busy = false;
		}
	}

	const attributes = $derived(Object.entries(test?.identity?.attributes ?? {}));
</script>

<section class="section" id="saml-form" aria-labelledby="saml-title">
	<h2 id="saml-title">{t('settings.saml_title')}</h2>
	<p class="section-note">{t('settings.saml_note')}</p>
	{#if loadError}
		<States kind="error" message={loadError} onretry={() => void load()} />
	{:else if !loaded}
		<States kind="loading" />
	{:else}
		{#if !loaded.https}
			<Notice tone="warning" message={t('settings.saml_needs_https')} />
		{/if}
		<div class="saml-addresses" id="saml-console">
			<h3>{t('settings.saml_console_title')}</h3>
			<p class="section-note">{t('settings.saml_console_note')}</p>
			<dl class="saml-console-list">
				<dt>{t('settings.saml_entity_id')}</dt>
				<dd><ValueCopy label={t('settings.saml_entity_id')} value={loaded.console.entity_id} /></dd>
				<dt>{t('settings.saml_acs_url')}</dt>
				<dd><ValueCopy label={t('settings.saml_acs_url')} value={loaded.console.acs_url} /></dd>
				<dt>{t('settings.saml_metadata_url')}</dt>
				<dd><ValueCopy label={t('settings.saml_metadata_url')} value={loaded.console.metadata_url} /></dd>
			</dl>
			{#if loaded.console_from === 'oidc_panel_url'}
				{@const [pre, post] = around(t('settings.saml_console_from_setting'), '{setting}')}
				<p class="section-note" id="saml-console-from">
					{pre}<a href="#oidc-panel-url">{t('settings.oidc_panel_url')}</a>{post}
				</p>
				{#if loaded.public_url && loaded.public_url !== loaded.console_url}
					<Notice
						tone="warning"
						message={t('settings.saml_console_differs', {
							setting: t('settings.oidc_panel_url'),
							address: loaded.console_url,
							variable: loaded.public_from,
							public: loaded.public_url
						})}
					/>
				{/if}
			{:else if loaded.console_from === 'request'}
				<p class="section-note" id="saml-console-from">{t('settings.saml_console_from_request')}</p>
			{:else if loaded.console_from}
				<p class="section-note" id="saml-console-from">
					{t('settings.saml_console_from_env', { variable: loaded.console_from })}
				</p>
			{/if}
		</div>

		<SuperAdminOnly note={false}>
			<form class="saml-form" novalidate onsubmit={save}>
				<Switch id="saml-enabled" label={t('settings.saml_enabled')} bind:checked={enabled} />
				<Field
					label={t('settings.saml_display_name')}
					id="saml-display-name"
					hint={t('settings.saml_display_name_hint')}
				>
					{#snippet children(f)}<Input {...f} maxlength={100} bind:value={displayName} />{/snippet}
				</Field>
				<Field
					label={t('settings.sso.button_icon')}
					id="saml-button-icon"
					hint={t('settings.sso.button_icon_help', { size: formatBytes(BUTTON_ICON_MAX) })}
					error={iconProblem || undefined}
				>
					{#snippet children(f)}<ButtonIconPicker
							id={f.id}
							describedby={f.describedby}
							invalid={f.invalid}
							value={buttonIcon}
							label={displayName.trim()
								? t('auth.login_sso_with', { provider: displayName.trim() })
								: t('auth.login_sso')}
							onchange={(icon) => (buttonIcon = icon)}
							onproblem={(message) => (iconProblem = message)}
						/>{/snippet}
				</Field>

				<fieldset class="saml-source" id="saml-metadata">
					<legend>{t('settings.saml_metadata')}</legend>
					<Radio
						name="saml-source"
						value="url"
						label={t('settings.saml_metadata_from_url')}
						bind:group={source}
					/>
					<Radio
						name="saml-source"
						value="file"
						label={t('settings.saml_metadata_from_file')}
						bind:group={source}
					/>
					{#if source === 'url'}
						<Field
							label={t('settings.saml_metadata_url_field')}
							id="saml-metadata-url"
							hint={t('settings.saml_metadata_url_hint')}
						>
							{#snippet children(f)}<Input {...f} type="url" bind:value={metadataUrl} />{/snippet}
						</Field>
					{:else}
						<Field label={t('settings.saml_metadata_file')} id="saml-metadata-file">
							{#snippet children(f)}<input
									id={f.id}
									type="file"
									accept=".xml,application/xml,application/samlmetadata+xml,text/xml"
									onchange={readFile}
								/>{/snippet}
						</Field>
						{#if fileName}<p class="section-note">{fileName}</p>{/if}
					{/if}
					{#if loaded.idp}
						<dl class="saml-idp">
							<dt>{t('settings.saml_idp_entity')}</dt>
							<dd>{loaded.idp.entity_id}</dd>
							<dt>{t('settings.saml_idp_sso')}</dt>
							<dd>{loaded.idp.sso_url}</dd>
							{#each loaded.idp.certificates ?? [] as c, i (i)}
								<dt>{t('settings.saml_idp_certificate')}</dt>
								<dd>
									{c.subject}, {t('settings.saml_valid_until')}
									<Time value={c.not_after} relative={false} />
								</dd>
							{/each}
						</dl>
					{:else}
						<p class="section-note">{t('settings.saml_no_metadata')}</p>
					{/if}
				</fieldset>

				<fieldset class="saml-attrs" id="saml-attributes">
					<legend>{t('settings.saml_attributes')}</legend>
					<Field
						label={t('settings.saml_attr_username')}
						id="saml-attr-username"
						hint={t('settings.saml_attr_username_hint')}
					>
						{#snippet children(f)}<Input {...f} bind:value={attrUsername} />{/snippet}
					</Field>
					<Field label={t('settings.saml_attr_email')} id="saml-attr-email">
						{#snippet children(f)}<Input {...f} bind:value={attrEmail} />{/snippet}
					</Field>
					<Field label={t('settings.saml_attr_name')} id="saml-attr-name">
						{#snippet children(f)}<Input {...f} bind:value={attrName} />{/snippet}
					</Field>
					<Field label={t('settings.saml_attr_groups')} id="saml-attr-groups">
						{#snippet children(f)}<Input {...f} bind:value={attrGroups} />{/snippet}
					</Field>
				</fieldset>

				<fieldset class="saml-roles" id="saml-roles">
					<legend>{t('settings.oidc_role_mapping')}</legend>
					<Field label={t('settings.oidc_default_role')} id="saml-default-role">
						{#snippet children(f)}<Select {...f} options={[...roles]} bind:value={defaultRole} />{/snippet}
					</Field>
					<RoleMapEditor
						id="saml-group-role-map"
						rows={roleMap}
						{roles}
						problems={mapProblems}
						onchange={(rows) => (roleMap = rows)}
						groupLabel={(n) => t('settings.signin.map_group_n', { n: formatNumber(n) })}
						roleLabel={(n) => t('settings.signin.map_role_n', { n: formatNumber(n) })}
						addLabel={t('settings.signin.map_add')}
					/>
					<Checkbox
						id="saml-allow-signup"
						label={t('settings.saml_allow_signup')}
						bind:checked={allowSignup}
					/>
				</fieldset>

				<div class="saml-buttons">
					<Button type="submit" variant="primary" {busy}>{t('actions.save')}</Button>
					<Button disabled={!loaded.idp} onclick={() => go(SAML_TEST_URL)}>{t('settings.saml_test')}</Button>
				</div>
				<FormStatus message={line.message} tone={line.tone} />
			</form>
		</SuperAdminOnly>

		<div class="saml-test" id="saml-test" aria-live="polite">
			<h3>{t('settings.saml_test_title')}</h3>
			{#if testError}
				<States kind="error" message={testError} onretry={() => void loadTest()} />
			{:else if !test}
				<p class="section-note">{t('settings.saml_test_none')}</p>
			{:else if test.ok && test.identity}
				<Notice
					tone="ok"
					message={t('settings.saml_test_ok', { username: test.identity.username, role: test.identity.role })}
				/>
				<p class="section-note"><Time value={test.at} /></p>
				<table class="saml-attr-table">
					<caption>{t('settings.saml_test_attributes')}</caption>
					<thead
						><tr
							><th scope="col">{t('settings.saml_attribute')}</th><th scope="col"
								>{t('settings.saml_values')}</th
							></tr
						></thead
					>
					<tbody>
						<tr><th scope="row">{t('settings.saml_name_id')}</th><td>{test.identity.name_id}</td></tr>
						{#each attributes as [name, values] (name)}
							<tr><th scope="row">{name}</th><td>{values.join(', ')}</td></tr>
						{/each}
					</tbody>
				</table>
			{:else}
				<Notice tone="danger" message={t('settings.saml_test_failed', { reason: test.error ?? '' })} />
			{/if}
		</div>
	{/if}
</section>

<style>
	.saml-addresses,
	.saml-form,
	.saml-test {
		display: grid;
		/* A long address scrolls in its row instead of widening the page */
		grid-template-columns: minmax(0, 1fr);
		gap: var(--space-3);
		max-width: var(--measure);
		margin-bottom: var(--space-5);
	}
	fieldset {
		display: grid;
		gap: var(--space-3);
		margin: 0;
		padding: 0;
		border: 0;
	}
	legend {
		margin-bottom: var(--space-2);
		font-weight: var(--strong);
	}
	.saml-idp {
		display: grid;
		grid-template-columns: max-content minmax(0, 1fr);
		gap: var(--space-1) var(--space-3);
		margin: 0;
	}
	.saml-idp dd {
		margin: 0;
		overflow-wrap: anywhere;
	}
	.saml-buttons {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
	.saml-attr-table {
		width: 100%;
		border-collapse: collapse;
	}
	.saml-attr-table th {
		width: 1%;
		padding-inline-end: var(--space-3);
		text-align: start;
		white-space: nowrap;
	}
	.saml-attr-table td {
		overflow-wrap: anywhere;
	}
	.saml-console-list {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--space-1);
		margin: 0;
	}
	.saml-console-list dt {
		font-weight: var(--strong);
	}
	.saml-console-list dd {
		margin: 0 0 var(--space-2);
		overflow-wrap: anywhere;
	}
	.saml-attr-table caption {
		text-align: start;
		font-weight: 600;
	}
	.saml-attr-table th,
	.saml-attr-table td {
		padding: var(--space-1) var(--space-2);
		border-bottom: 1px solid var(--border);
		text-align: start;
	}
</style>
