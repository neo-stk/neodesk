<!--
  The NeoDesk client's configuration-check policy of a connection: the
  switch that has the agent job place it (off by default), the minimum
  client version its check asks for, the checks left out because a value
  of this installation doesn't fit, and the policy as a file for an agent
  NeoDesk doesn't manage.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import {
		downloadClientPolicy,
		policyProducts,
		policySystems,
		updateConnection,
		type Connection,
		type PolicyProduct,
		type PolicySystem
	} from '#lib/api/wazuh.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { canWrite } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import { policyWarningKeys, productLabels, systemLabels } from './client-policy.ts';
	import { saveFile } from '#lib/util/save-file.ts';

	let { connection, onchange }: { connection: Connection; onchange: () => void } = $props();
	let saved = $state.raw(untrack(() => connection));
	let enabled = $state(untrack(() => connection.sca_policy));
	let minVersion = $state(untrack(() => connection.client_min_version));
	let system = $state<PolicySystem>('windows');
	let product = $state<PolicyProduct>('neodesk-desktop');
	let busy = $state(false);
	let error = $state('');
	let downloadError = $state('');
	const dirty = $derived(enabled !== saved.sca_policy || minVersion.trim() !== saved.client_min_version);
	const disabled = $derived(!canWrite('server.config') || saved.orphaned || connection.setup_running || busy);
	const warnings = $derived(policyWarningKeys(saved));
	const messageOf = (err: unknown) => (err instanceof Error ? err.message : t('errors.server_error'));
	const systemOptions = policySystems.map((value) => ({ value, label: systemLabels[value] }));
	// The Companion runs on Windows only
	const productOptions = $derived(
		policyProducts
			.filter((value) => system === 'windows' || value !== 'neodesk-companion')
			.map((value) => ({ value, label: productLabels[value] }))
	);

	$effect(() => {
		if (system === 'linux' && product === 'neodesk-companion') product = 'neodesk-desktop';
	});

	async function save(event: SubmitEvent) {
		event.preventDefault();
		if (disabled || !dirty) return;
		busy = true;
		error = '';
		try {
			saved = await updateConnection(saved.id, {
				...(enabled !== saved.sca_policy ? { sca_policy: enabled } : {}),
				...(minVersion.trim() !== saved.client_min_version ? { client_min_version: minVersion.trim() } : {})
			});
			enabled = saved.sca_policy;
			minVersion = saved.client_min_version;
			onchange();
		} catch (err) {
			error = messageOf(err);
		} finally {
			busy = false;
		}
	}

	async function download() {
		busy = true;
		downloadError = '';
		try {
			const { blob, filename } = await downloadClientPolicy(saved.id, system, product);
			saveFile(blob, filename);
		} catch (err) {
			downloadError = messageOf(err);
		} finally {
			busy = false;
		}
	}
</script>

<FormSection title={t('wazuh_policy.title')} id="wazuh-client-policy">
	<form onsubmit={save}>
		<Switch
			label={t('wazuh_policy.switch')}
			hint={t('wazuh_policy.switch_help')}
			bind:checked={enabled}
			{disabled}
		/>
		<p class="note">{t('wazuh_policy.rollout_only')}</p>
		<Field label={t('wazuh_policy.min_version')} hint={t('wazuh_policy.min_version_help')} width="short">
			{#snippet children(f)}<Input {...f} bind:value={minVersion} placeholder="1.6.0" {disabled} />{/snippet}
		</Field>
		{#if dirty}<Button variant="primary" type="submit" {disabled}>{t('actions.save')}</Button>{/if}
	</form>
	{#if error}<Notice tone="danger" message={error} />{/if}
	{#if warnings.length}
		<Notice tone="warning" title={t('wazuh_policy.left_out')}>
			<ul>
				{#each warnings as key (key)}<li>{t(key)}</li>{/each}
			</ul>
		</Notice>
	{/if}
	<h3>{t('wazuh_policy.download_title')}</h3>
	<p class="note">{t('wazuh_policy.download_help')}</p>
	<div class="download">
		<Field label={t('wazuh_policy.os')} width="short">
			{#snippet children(f)}<Select {...f} options={systemOptions} bind:value={system} />{/snippet}
		</Field>
		<Field label={t('wazuh_policy.product')} width="medium">
			{#snippet children(f)}<Select {...f} options={productOptions} bind:value={product} />{/snippet}
		</Field>
		<Button size="sm" onclick={() => void download()} disabled={busy || saved.orphaned}
			>{t('wazuh_policy.download')}</Button
		>
	</div>
	{#if downloadError}<Notice tone="danger" message={downloadError} />{/if}
</FormSection>

<style>
	form {
		display: grid;
		gap: var(--space-3);
	}
	h3 {
		margin: var(--space-3) 0 0;
		font-size: var(--text-md);
	}
	.note {
		margin: 0;
		color: var(--text-secondary);
	}
	ul {
		margin: 0;
		padding-left: var(--space-4);
	}
	.download {
		display: flex;
		flex-wrap: wrap;
		align-items: end;
		gap: var(--space-3);
	}
</style>
