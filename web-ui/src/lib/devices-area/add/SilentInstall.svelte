<!--
  Devices › Add computers › Silent install (/devices/add?tab=silent-install,
  ?tab=receiver before; enrollment.manage): install NeoDesk Companion on a
  computer without anyone clicking through it. The admin gives a token (pasted, or made here with
  the token dialog, which starts on a rollout token for many computers,
  A278, and also picks the folder and the policies) and
  optionally a folder, and gets the silent msiexec command and a download:
  the Companion release's MSI as neodesk-companion.msi with an install.cmd
  that runs the command (console/routes/silentinstall). The MSI comes from
  the release imported on the NeoDesk Companion tab; without one the page
  says where to import it.

  Its own tab and not a part of the NeoDesk Companion tab: that tab is about
  the Companion release and pairing a waiting Companion, this one is a token
  and a command for an install that joins on its own. It reuses the
  release imported there.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import {
		downloadInstaller,
		getSilentInstallSetup,
		type SilentInstallSetup
	} from '#lib/api/silent-install.ts';
	import { ApiError } from '#lib/api/client.ts';
	import type { NewToken } from '#lib/api/tokens.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import { onRefresh } from '#lib/shell/page.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import CodeBlock from '#lib/ui/CodeBlock.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Select from '#lib/ui/Select.svelte';
	import States from '#lib/ui/States.svelte';
	import ValueField from '#lib/ui/ValueField.svelte';
	import { folderOptions, loadPlaces, type Places } from './placement.ts';
	import {
		ARCH_LABEL,
		MSI_NAME,
		installCommand,
		properties,
		tokenLooksRight
	} from './silent-install-command.ts';
	import TokenDialog from './TokenDialog.svelte';

	let setup = $state.raw<SilentInstallSetup | null>(null);
	let loadError = $state('');
	let places = $state<Places>({ folders: [], orgs: [] });

	let token = $state('');
	let folder = $state('0');
	let arch = $state('x86_64');
	let creating = $state(false);

	let busy = $state(false);
	let status = $state<{ message: string; tone: 'neutral' | 'ok' | 'error' }>({
		message: '',
		tone: 'neutral'
	});

	async function load() {
		try {
			setup = await getSilentInstallSetup();
			loadError = '';
			const archs = setup.release?.packages.map((p) => p.arch) ?? [];
			if (archs.length && !archs.includes(arch)) arch = archs[0] ?? 'x86_64';
		} catch (err) {
			loadError = err instanceof Error && err.message ? err.message : t('errors.server_error');
		}
	}

	onMount(() => {
		void load();
		void loadPlaces().then((p) => (places = p));
	});
	$effect(() => onRefresh(() => void load()));

	const tokenOk = $derived(tokenLooksRight(token));
	const values = $derived({
		idServer: setup?.server.id_server ?? '',
		key: setup?.server.key ?? '',
		api: setup?.server.api_server ?? '',
		token: tokenOk ? token.trim() : '',
		group: Number(folder) || 0
	});
	const command = $derived(installCommand(values));
	const props = $derived(properties(values));
	const folderChoices = $derived(folderOptions(places.folders, t('onboard.invite.no_folder')));
	const archChoices = $derived(
		(setup?.release?.packages ?? []).map((p) => ({ value: p.arch, label: t(ARCH_LABEL[p.arch] ?? p.arch) }))
	);

	function created(made: NewToken | null) {
		creating = false;
		if (made?.token) {
			token = made.token;
			status = { message: t('silent_install.token_filled'), tone: 'ok' };
		}
	}

	async function download() {
		if (busy || !tokenOk) return;
		busy = true;
		status = { message: t('silent_install.downloading'), tone: 'neutral' };
		try {
			const { blob, filename } = await downloadInstaller({ token: token.trim(), group: values.group, arch });
			const url = URL.createObjectURL(blob);
			const a = document.createElement('a');
			a.href = url;
			a.download = filename;
			a.click();
			setTimeout(() => URL.revokeObjectURL(url), 0);
			status = { message: t('silent_install.downloaded'), tone: 'ok' };
		} catch (err) {
			status = {
				message: err instanceof ApiError || err instanceof Error ? err.message : t('errors.server_error'),
				tone: 'error'
			};
		} finally {
			busy = false;
		}
	}
</script>

<div class="add-tab silent-install-page">
	{#if loadError}
		<States kind="error" message={loadError} onretry={() => void load()} />
	{:else if !setup}
		<States kind="loading" />
	{:else}
		<div class="page-cols">
			<div class="page-main">
				<section class="section" aria-labelledby="silent-install-token-title">
					<div class="section-head">
						<h2 id="silent-install-token-title">{t('silent_install.token_title')}</h2>
					</div>
					<p class="section-note">{t('silent_install.token_note')}</p>
					<Field
						label={t('silent_install.token')}
						hint={t('silent_install.token_hint')}
						error={token.trim() && !tokenOk ? t('silent_install.token_invalid') : undefined}
					>
						{#snippet children(f)}
							<Input
								{...f}
								width="host"
								autocomplete="off"
								spellcheck={false}
								class="silent-install-token"
								bind:value={token}
							/>
						{/snippet}
					</Field>
					<div class="form-actions">
						<Button flush icon="add" class="silent-install-new-token" onclick={() => (creating = true)}
							>{t('silent_install.create_rollout')}</Button
						>
					</div>
					{#if places.folders.length}
						<Field label={t('onboard.invite.folder')} hint={t('silent_install.folder_hint')}>
							{#snippet children(f)}
								<Select {...f} width="medium" options={folderChoices} bind:value={folder} />
							{/snippet}
						</Field>
					{/if}
					{#if archChoices.length > 1}
						<Field label={t('silent_install.arch')}>
							{#snippet children(f)}
								<Select {...f} width="medium" options={archChoices} bind:value={arch} />
							{/snippet}
						</Field>
					{/if}
				</section>

				<section class="section" aria-labelledby="silent-install-install-title">
					<div class="section-head">
						<h2 id="silent-install-install-title">{t('silent_install.install_title')}</h2>
					</div>
					{#if !setup.release}
						<Notice tone="warning">
							{t('silent_install.no_release')}
							<a href={link('/devices/add?tab=companion')}>{t('nav.companion')}</a>
						</Notice>
					{:else}
						<p class="section-note">{t('silent_install.install_note', { msi: MSI_NAME })}</p>
						<div class="form-actions">
							<Button
								variant="primary"
								icon="download"
								{busy}
								disabled={!tokenOk}
								class="silent-install-download"
								onclick={() => void download()}>{t('silent_install.download')}</Button
							>
							<FormStatus message={status.message} tone={status.tone} />
						</div>
						{#if tokenOk}
							<CodeBlock code={command} title={t('silent_install.command')} />
						{:else}
							<p class="text-muted silent-install-wait">{t('silent_install.command_needs_token')}</p>
						{/if}
					{/if}
				</section>
			</div>

			<aside class="page-side" aria-label={t('silent_install.properties_title')}>
				<section class="section" aria-labelledby="silent-install-props-title">
					<div class="section-head">
						<h2 id="silent-install-props-title">{t('silent_install.properties_title')}</h2>
					</div>
					<p class="section-note">{t('silent_install.properties_note')}</p>
					<dl class="facts silent-install-props">
						{#each props as p (p.name)}
							<dt><code>{p.name}</code></dt>
							<dd><ValueField value={p.value} label={p.name} hidden={p.name === 'TOKEN'} /></dd>
						{/each}
					</dl>
				</section>
			</aside>
		</div>
	{/if}
</div>

{#if creating}
	<TokenDialog token={null} kind="rollout" onclose={() => (creating = false)} onsaved={created} />
{/if}

<style>
	.silent-install-page :global(.code-block) {
		white-space: pre-wrap;
		word-break: break-all;
	}
	/* The side column is narrow: each name above its value, as .facts does on a phone */
	.facts.silent-install-props {
		grid-template-columns: minmax(0, 1fr);
	}
	.silent-install-props dt {
		min-height: 0;
		padding-bottom: 0;
		border-bottom: 0;
	}
	.silent-install-props dd {
		padding-top: var(--space-1);
	}
	.silent-install-props dd > :global(*) {
		flex: 1;
		min-width: 0;
	}
	.silent-install-props dt code {
		font-size: var(--text-sm);
	}
</style>
