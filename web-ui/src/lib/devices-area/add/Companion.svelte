<!--
  Devices › Add computers › NeoDesk Companion (/devices/add?tab=companion;
  /agents, /generator and ?tab=agents before): the signed Companion release
  this server serves on its download page, the automatic import of new
  releases and the versions installed Companions run, how to set the
  Companion up, where people get it, and where its name and logo come from.

  The page needs one of the four admin roles (requireAdmin, DECISIONS R7).
  Reading and importing the release, and pausing the automatic import,
  need enrollment.manage; Pair with code
  (the overview's pairing dialog) needs enrollment.approve; the branding
  link branding.edit.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { ApiError } from '#lib/api/client.ts';
	import {
		availableReleases,
		getAutoImport,
		getImportSource,
		importRelease,
		installerCount,
		listReleases,
		setApproval,
		setAutoImportPaused,
		setImportSource,
		setKeepReleases,
		type AutoImport,
		type CompanionAvailable,
		type CompanionRelease,
		type ImportSource,
		type ImportSourceKind
	} from '#lib/api/companion.ts';
	import NoAccess from '#lib/shell/NoAccess.svelte';
	import { importResult, releaseError } from '#lib/clients/companion.ts';
	import { externalLinks } from '#lib/clients/links.ts';
	import { around, pieces } from '#lib/clients/text.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { has, t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import { onRefresh } from '#lib/shell/page.svelte.ts';
	import { can, session } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Disclosure from '#lib/ui/Disclosure.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Icon from '#lib/ui/Icon.svelte';
	import Input from '#lib/ui/Input.svelte';
	import ListRow from '#lib/ui/ListRow.svelte';
	import Radio from '#lib/ui/Radio.svelte';
	import Select from '#lib/ui/Select.svelte';
	import ReadOnlyHint from '#lib/ui/ReadOnlyHint.svelte';
	import RowList from '#lib/ui/RowList.svelte';
	import States from '#lib/ui/States.svelte';
	import Steps from '#lib/ui/Steps.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import Time from '#lib/ui/Time.svelte';
	import ValueField from '#lib/ui/ValueField.svelte';
	import Version from '#lib/ui/Version.svelte';
	import CompanionRollout from './CompanionRollout.svelte';
	import { isAdminRole } from '#lib/rules/access.ts';

	const GITHUB_RELEASES = 'https://github.com/neo-stk/neodesk-client/releases';
	/** The scheme a mirror address starts with, shown as the field's hint */
	const MIRROR_URL_PREFIX = 'https://';
	const allowed = isAdminRole(session.user?.role);
	const canImport = can('enrollment.manage');

	/** The server's message for a failed request, in the console's words */
	function why(err: unknown): string {
		const fallback = tf('companion.request_failed', 'The request could not be completed.');
		if (err instanceof ApiError && (err.status === 403 || err.status === 0)) return err.message;
		const raw = err instanceof Error ? err.message : '';
		return releaseError(raw, (k) => (has(k) ? t(k) : undefined), fallback);
	}

	/* ── Release ── */

	let latest = $state.raw<CompanionRelease | null>(null);
	let loaded = $state(false);
	let loadError = $state<string | null>(null);

	async function load(): Promise<void> {
		if (!allowed) return;
		// Reading the release needs enrollment.manage too: say so instead of asking
		if (!canImport) {
			loaded = true;
			return;
		}
		await Promise.all([
			(async () => {
				try {
					const list = await listReleases();
					latest = list[0] ?? null;
					loadError = null;
				} catch (err) {
					loadError = why(err);
				} finally {
					loaded = true;
				}
			})(),
			loadAuto(),
			loadOptions()
		]);
	}

	let importing = $state(false);
	let status = $state<{ message: string; tone: 'neutral' | 'ok' | 'error' }>({
		message: '',
		tone: 'neutral'
	});

	/** How often the page asks whether a running import has ended */
	const IMPORT_POLL_MS = 3000;
	let gone = false;
	$effect(() => () => {
		gone = true;
	});

	/**
	 * Import the latest release. The server answers once it checked the
	 * release's tag and downloads its files after the answer, which takes
	 * minutes on a slow line: the page waits for the import's end in the
	 * automatic import's state. An import that runs already (by hand
	 * elsewhere, or the automatic one) is waited for the same way.
	 */
	async function runImport() {
		if (importing) return;
		importing = true;
		status = { message: t('companion.sync_importing'), tone: 'neutral' };
		try {
			await importRelease(importTag());
		} catch (err) {
			if (!(err instanceof ApiError && err.code === 'import_running')) {
				status = { message: why(err), tone: 'error' };
				importing = false;
				return;
			}
		}
		await waitForImport();
	}

	/** Shows the running import's progress until it ends, then its result */
	async function waitForImport() {
		importing = true;
		status = { message: t('companion.sync_importing'), tone: 'neutral' };
		while (!gone) {
			await new Promise((resolve) => setTimeout(resolve, IMPORT_POLL_MS));
			let state: AutoImport;
			try {
				state = await getAutoImport();
			} catch {
				continue;
			}
			showAuto(state);
			const result = importResult(
				state,
				t('companion.sync_imported'),
				(k) => (has(k) ? t(k) : undefined),
				t('companion.request_failed')
			);
			if (result) {
				status = result;
				importing = false;
				await load();
				return;
			}
		}
	}

	/* ── Automatic import ── */

	let auto = $state.raw<AutoImport | null>(null);
	let autoError = $state<string | null>(null);
	/** The switch: on while the automatic import runs */
	let autoOn = $state(true);
	let pausing = $state(false);
	let autoStatus = $state<{ message: string; tone: 'neutral' | 'ok' | 'error' }>({
		message: '',
		tone: 'neutral'
	});

	function showAuto(state: AutoImport) {
		auto = state;
		autoOn = !state.paused && !state.off;
		keep = String(state.keep_releases ?? '');
		autoError = null;
	}

	async function loadAuto(): Promise<void> {
		try {
			const state = await getAutoImport();
			showAuto(state);
			// An import that runs as the page opens: show it and wait for it
			if (state.importing && canImport && !importing) void waitForImport();
		} catch (err) {
			autoError = why(err);
		}
	}

	async function switchAuto(on: boolean) {
		if (pausing) return;
		pausing = true;
		autoStatus = { message: '', tone: 'neutral' };
		try {
			showAuto(await setAutoImportPaused(!on));
			autoStatus = {
				message: on ? t('companion.auto_resumed') : t('companion.auto_paused_done'),
				tone: 'ok'
			};
		} catch (err) {
			autoOn = !on;
			autoStatus = { message: why(err), tone: 'error' };
		} finally {
			pausing = false;
		}
	}

	/** The newest releases that stay, as the select has it; '0' is all */
	let keep = $state('');
	let keeping = $state(false);
	const KEEP_CHOICES = [1, 2, 3, 5, 10];
	const keepOptions = $derived(
		[...new Set([...KEEP_CHOICES, auto?.keep_releases ?? 0])]
			.filter((n) => n > 0)
			.sort((a, b) => a - b)
			.map((n) => ({ value: String(n), label: formatNumber(n) }))
			.concat({ value: '0', label: t('companion.keep_all') })
	);

	async function changeKeep(value: string) {
		if (keeping) return;
		keeping = true;
		autoStatus = { message: '', tone: 'neutral' };
		try {
			showAuto(await setKeepReleases(Number(value)));
			autoStatus = { message: t('companion.keep_saved'), tone: 'ok' };
		} catch (err) {
			keep = String(auto?.keep_releases ?? '');
			autoStatus = { message: why(err), tone: 'error' };
		} finally {
			keeping = false;
		}
	}

	const hours = $derived(formatNumber(auto?.interval_hours ?? 6));

	/** What the last look of the automatic import found */
	function resultText(state: AutoImport): string {
		switch (state.last_result) {
			case 'imported':
				return t('companion.auto_result_imported');
			case 'up_to_date':
				return t('companion.auto_result_up_to_date');
			case 'failed': {
				const raw = state.last_error ?? '';
				const error =
					releaseError(raw, (k) => (has(k) ? t(k) : undefined), raw) || t('companion.request_failed');
				return t('companion.auto_result_failed', { error });
			}
			default:
				return '';
		}
	}

	function kindLabel(kind: string | null): string {
		if (kind === 'generic') return t('companion.kind_generic');
		if (kind === 'embedded') return t('companion.kind_embedded');
		return kind ?? '';
	}

	/* ── Import options (collapsed disclosure) ── */

	/** The releases the source offers, newest first */
	let available = $state.raw<CompanionAvailable[]>([]);
	/** The version the Import button imports; the newest by default */
	let selectedTag = $state('');
	/** A failed load of the source and the approval, and of the versions */
	let optionsError = $state<string | null>(null);
	let versionsError = $state<string | null>(null);

	let source = $state.raw<ImportSource | null>(null);
	let sourceChoice = $state<ImportSourceKind>('github');
	/** The https mirror URL the admin types; the saved one is never shown */
	let mirrorUrl = $state('');
	let savingSource = $state(false);
	let sourceStatus = $state<{ message: string; tone: 'neutral' | 'ok' | 'error' }>({
		message: '',
		tone: 'neutral'
	});

	let requireApproval = $state(false);
	let approvedTag = $state('');
	let approving = $state(false);
	let approvalStatus = $state<{ message: string; tone: 'neutral' | 'ok' | 'error' }>({
		message: '',
		tone: 'neutral'
	});

	/** Source and approval are the server's own, so they load with the page.
	 *  The version list asks the source (GitHub by default, which allows few
	 *  requests per address), so it waits until Options is opened. */
	async function loadOptions(): Promise<void> {
		optionsError = null;
		await loadSource();
	}

	/** Load the version list when Options is opened, until it has loaded once. */
	let versionsLoaded = false;
	function loadVersionsOnce(): void {
		if (!versionsLoaded) void loadAvailable();
	}

	/** The newest load of the versions; a slower one before it asked the old source */
	let versionsRun = 0;
	async function loadAvailable(): Promise<void> {
		const run = ++versionsRun;
		versionsLoaded = true;
		versionsError = null;
		try {
			const list = await availableReleases();
			if (run !== versionsRun) return;
			available = list;
			// Keep a chosen tag the source still offers, else take the newest
			if (!selectedTag || !list.some((r) => r.tag === selectedTag)) {
				selectedTag = list[0]?.tag ?? '';
			}
		} catch (err) {
			if (run !== versionsRun) return;
			versionsLoaded = false;
			versionsError = why(err);
		}
	}

	/** Source, and the approval state it carries from the two settings rows,
	 *  so the "waits for approval" line shows without fetching the rollout
	 *  (which walks every device). */
	async function loadSource(): Promise<void> {
		try {
			const s = await getImportSource();
			source = s;
			sourceChoice = s.source;
			mirrorUrl = '';
			requireApproval = !!s.require_approval;
			approvedTag = s.approved_tag ?? '';
		} catch (err) {
			optionsError = why(err);
		}
	}

	/** The newest version the source offers */
	const newestTag = $derived(available[0]?.tag ?? '');
	/** The tag the Import button sends: the selected one, empty for the newest */
	function importTag(): string {
		return selectedTag && selectedTag !== newestTag ? selectedTag : '';
	}

	const versionOptions = $derived(
		available.map((r) => ({
			value: r.tag,
			label: r.imported
				? tf('companion.version_imported', '{version} (imported)', { version: r.version || r.tag })
				: r.version || r.tag
		}))
	);

	/** The selected version is older than the newest one already imported */
	const olderThanImported = $derived.by(() => {
		const newestImported = available.findIndex((r) => r.imported);
		const selected = available.findIndex((r) => r.tag === selectedTag);
		return newestImported >= 0 && selected > newestImported;
	});

	/** A release tag's bare version (companion-v1.0.1 -> 1.0.1) */
	function versionOf(tag: string): string {
		return tag.replace(/^(companion|support)-v/, '');
	}
	/** The version the Import button takes, shown on the button itself */
	const selectedVersion = $derived(
		available.find((r) => r.tag === selectedTag)?.version || versionOf(selectedTag)
	);
	/** The Import button's label: the picked version, or the newest */
	const importLabel = $derived(
		importTag()
			? tf('companion.import_version', 'Import {version}', { version: selectedVersion })
			: t('companion.sync_import')
	);

	/** The approved version (the Production pin), shown without its tag prefix */
	const approvedVersion = $derived(versionOf(approvedTag));
	/** The newest imported release approval hasn't let out yet: it is not the
	 *  approved one, so it waits for an admin to approve it below. Taken from
	 *  the imported release, not what the source offers, so the line still
	 *  shows when the source can't be reached or no longer lists it. */
	const waiting = $derived.by(() => {
		if (!requireApproval || !latest?.tag || latest.tag === approvedTag) return undefined;
		return { tag: latest.tag, version: versionOf(latest.tag) };
	});

	/** A typed mirror URL that may be saved (the server checks it too) */
	const mirrorValid = $derived(/^https:\/\/\S+/i.test(mirrorUrl.trim()));

	/** Pick GitHub or a folder: saved at once. HTTPS saves with its button. */
	async function pickSource(kind: ImportSourceKind): Promise<void> {
		if (savingSource) return;
		sourceChoice = kind;
		sourceStatus = { message: '', tone: 'neutral' };
		if (kind === 'https') return;
		savingSource = true;
		try {
			await applySource({ source: kind, url: '' });
		} catch (err) {
			sourceChoice = source?.source ?? 'github';
			sourceStatus = { message: why(err), tone: 'error' };
		} finally {
			savingSource = false;
		}
	}

	async function saveMirror(): Promise<void> {
		if (savingSource || !mirrorValid) return;
		savingSource = true;
		sourceStatus = { message: '', tone: 'neutral' };
		try {
			await applySource({ source: 'https', url: mirrorUrl.trim() });
		} catch (err) {
			sourceStatus = { message: why(err), tone: 'error' };
		} finally {
			savingSource = false;
		}
	}

	/** Save a source, then reload the source and the versions it offers */
	async function applySource(body: { source: ImportSourceKind; url: string }): Promise<void> {
		const s = await setImportSource(body);
		source = s;
		sourceChoice = s.source;
		mirrorUrl = '';
		sourceStatus = { message: tf('companion.source_saved', 'Saved.'), tone: 'ok' };
		await loadAvailable();
	}

	async function toggleApproval(on: boolean): Promise<void> {
		if (approving) return;
		approving = true;
		approvalStatus = { message: '', tone: 'neutral' };
		try {
			await setApproval(on);
			requireApproval = on;
			await loadSource();
		} catch (err) {
			requireApproval = !on;
			approvalStatus = { message: why(err), tone: 'error' };
		} finally {
			approving = false;
		}
	}

	$effect(() => untrack(() => void load()));
	$effect(() => onRefresh(() => void load()));

	/** The download page's full address, to copy and send */
	const portal = typeof location !== 'undefined' ? `${location.origin}/portal` : '/portal';

	/** The imported release in one line: when, how many installers, signature checked */
	const releaseLine = $derived(
		latest
			? pieces(
					t(latest.imported_at ? 'companion.release_facts' : 'companion.release_facts_undated', {
						count: formatNumber(installerCount(latest))
					}),
					['date']
				)
			: []
	);
	/** The last check and what it found ("2 hours ago, no new release") */
	const checkLine = $derived(
		auto?.last_check && resultText(auto)
			? pieces(t('companion.auto_check_line'), ['date', 'result'])
			: [{ slot: 'date' }]
	);
	/** The last import and when ("companion-v0.0.15, yesterday") */
	const importLine = $derived(
		auto?.last_import_at
			? pieces(t('companion.auto_import_line'), ['version', 'date'])
			: [{ slot: 'version' }]
	);
	const [pausedPre, pausedPost] = $derived(
		around(
			auto?.paused_by
				? t('companion.auto_paused_by', { name: auto.paused_by })
				: t('companion.auto_paused_at'),
			'{date}'
		)
	);
</script>

{#snippet step4()}{@const [pre, post] = around(
		t('companion.step4'),
		'{page}'
	)}{pre}{#if can('enrollment.approve')}<a href={link('/registrations')}>{t('nav.registrations')}</a
		>{:else}{t('nav.registrations')}{/if}{post}{/snippet}

{#snippet externalMark()}<Icon name="open_in_new" class="row-chevron" />{/snippet}

{#if !allowed}
	<NoAccess />
{:else}
	<div class="add-tab companion-page">
		<ReadOnlyHint writes={['enrollment.manage', 'enrollment.approve']} />

		<div class="page-cols">
			<div class="page-main">
				<section class="section" aria-labelledby="companion-sync-title">
					<div class="section-head"><h2 id="companion-sync-title">{t('companion.sync_title')}</h2></div>
					<p class="section-note">{t('companion.sync_hint')}</p>

					<dl class="facts companion-release" aria-live="polite">
						<dt>{t('companion.release_label')}</dt>
						<dd>
							{#if !canImport}
								<span class="text-muted">{t('companion.sync_no_permission')}</span>
							{:else if !loaded}
								<span class="text-muted">{t('common.loading')}</span>
							{:else if loadError}
								<States kind="error" message={loadError} onretry={() => void load()} />
							{:else if latest}
								{#if latest.tag}<Version version={latest.tag} />{:else}{t('companion.release_label')}{/if}
								<span class="text-muted"
									>{#each releaseLine as p, i (i)}{#if p.slot}<Time
												value={latest.imported_at}
												relative={false}
											/>{:else}{p.text}{/if}{/each}</span
								>
							{:else}
								<span class="text-muted">{t('companion.sync_empty')}</span>
							{/if}
						</dd>
					</dl>

					{#if requireApproval && waiting}
						<p class="companion-waiting">
							{tf('companion.approval_waiting', '{version} waits for approval.', {
								version: waiting.version
							})}
							<a href="#companion-rollout"
								>{tf('companion.approval_where', 'Approve it in the update groups below.')}</a
							>
						</p>
					{/if}

					{#if canImport}
						<div class="form-actions">
							<Button
								variant="primary"
								busy={importing}
								class="companion-import"
								onclick={() => void runImport()}>{importLabel}</Button
							>
							<FormStatus message={status.message} tone={status.tone} />
						</div>

						<Disclosure
							title={tf('companion.options_title', 'Options')}
							level={3}
							class="companion-options-disc"
							ontoggle={(open) => {
								if (open) loadVersionsOnce();
							}}
						>
							<div class="companion-options">
								{#if optionsError}<FormStatus message={optionsError} tone="error" />{/if}
								{#if versionsError}<FormStatus message={versionsError} tone="error" />{/if}

								<div class="option">
									<span class="option-label" id="companion-source-label"
										>{tf('companion.source_label', 'Import source')}</span
									>
									<fieldset class="choices" disabled={savingSource}>
										<legend class="sr-only">{tf('companion.source_label', 'Import source')}</legend>
										<Radio
											name="companion-source"
											value="github"
											label={tf('companion.source_github', 'GitHub')}
											bind:group={sourceChoice}
											onchange={() => void pickSource('github')}
										/>
										<Radio
											name="companion-source"
											value="folder"
											label={tf('companion.source_folder', 'Server folder')}
											bind:group={sourceChoice}
											onchange={() => void pickSource('folder')}
										/>
										<Radio
											name="companion-source"
											value="https"
											label={tf('companion.source_https', 'HTTPS mirror')}
											bind:group={sourceChoice}
											onchange={() => void pickSource('https')}
										/>
									</fieldset>

									{#if source?.own_key}
										<p class="text-muted">
											{tf(
												'companion.source_own_key',
												'Generic Companions always update from the official GitHub releases. This source is for the releases signed with your own key.'
											)}
										</p>
									{/if}

									{#if sourceChoice === 'folder'}
										<span class="option-field"
											><ValueField
												value={source?.path ?? ''}
												label={tf('companion.source_folder_path', 'Folder to copy releases to')}
												empty={tf('companion.source_folder_unset', 'No folder set')}
											/></span
										>
										<p class="text-muted">
											{tf(
												'companion.source_folder_hint',
												"Put a Companion release's files here as they are on GitHub: the manifest, its signature, SHA256SUMS and the packages."
											)}
										</p>
									{:else if sourceChoice === 'https'}
										{#if source?.url_set}
											<p class="text-muted">
												{tf('companion.source_mirror_host', 'Mirror: {host}', {
													host: source.url_host ?? ''
												})}
											</p>
										{/if}
										<div class="form-actions">
											<Input
												type="url"
												width="host"
												placeholder={MIRROR_URL_PREFIX}
												bind:value={mirrorUrl}
												disabled={savingSource}
												aria-label={tf('companion.source_mirror_url', 'HTTPS mirror address')}
											/>
											<Button busy={savingSource} disabled={!mirrorValid} onclick={() => void saveMirror()}
												>{tf('companion.source_save', 'Save')}</Button
											>
										</div>
									{/if}
									<FormStatus message={sourceStatus.message} tone={sourceStatus.tone} />
								</div>

								<div class="option">
									<label class="option-label" for="companion-version"
										>{tf('companion.version_label', 'Import version')}</label
									>
									<span class="option-field"
										><Select
											id="companion-version"
											width="medium"
											options={versionOptions}
											bind:value={selectedTag}
											disabled={!available.length}
										/></span
									>
									{#if olderThanImported}
										<FormStatus
											message={tf(
												'companion.older_than_imported',
												'Older than a version you already imported. Computers that have a newer one keep it.'
											)}
											tone="neutral"
										/>
									{/if}
								</div>

								<div class="option">
									<Switch
										label={tf('companion.approval_label', 'Require approval before rollout')}
										bind:checked={requireApproval}
										disabled={approving}
										onchange={(e) => void toggleApproval(e.currentTarget.checked)}
									/>
									{#if requireApproval}
										<p class="text-muted">
											{approvedTag
												? tf('companion.approved_is', 'Approved: {version}', {
														version: approvedVersion
													})
												: tf('companion.approved_none', 'Approved: none yet')}
										</p>
									{/if}
									<FormStatus message={approvalStatus.message} tone={approvalStatus.tone} />
								</div>
							</div>
						</Disclosure>
					{/if}
				</section>

				{#if canImport}
					<section class="section companion-auto" aria-labelledby="companion-auto-title">
						<div class="section-head"><h2 id="companion-auto-title">{t('companion.auto_title')}</h2></div>
						<p class="section-note">
							{t(requireApproval ? 'companion.auto_hint_approval' : 'companion.auto_hint', { hours })}
						</p>

						{#if autoError}
							<States kind="error" message={autoError} onretry={() => void loadAuto()} />
						{:else if !auto}
							<States kind="loading" />
						{:else}
							<div class="form-actions">
								<Switch
									label={t('companion.auto_switch')}
									bind:checked={autoOn}
									disabled={pausing || !!auto.off}
									class="companion-auto-switch"
									onchange={(e) => void switchAuto(e.currentTarget.checked)}
								/>
								<FormStatus message={autoStatus.message} tone={autoStatus.tone} />
							</div>
							{#if auto.keep_releases != null}
								<div class="companion-keep">
									<label class="option-label" for="companion-keep">{t('companion.keep_label')}</label>
									<span class="option-field"
										><Select
											id="companion-keep"
											width="short"
											options={keepOptions}
											bind:value={keep}
											disabled={keeping}
											aria-describedby="companion-keep-hint"
											onchange={(e) => void changeKeep(e.currentTarget.value)}
										/></span
									>
									<p id="companion-keep-hint" class="text-muted">{t('companion.keep_hint')}</p>
								</div>
							{/if}

							<dl class="facts companion-auto-facts" aria-live="polite">
								<dt>{t('companion.auto_state_label')}</dt>
								<dd class="companion-auto-state">
									{#if auto.off}{t(
											'companion.auto_off_env'
										)}{:else if auto.paused}{pausedPre}{#if auto.paused_at}<Time
												value={auto.paused_at}
											/>{/if}{pausedPost}{:else}{t('companion.auto_on', { hours })}{/if}
								</dd>
								<dt>{t('companion.auto_last_check')}</dt>
								<dd class="companion-auto-check">
									{#if auto.last_check}{#each checkLine as p, i (i)}{#if p.slot === 'date'}<Time
													value={auto.last_check}
												/>{:else if p.slot === 'result'}<span
													class={auto.last_result === 'failed' ? 'text-danger' : 'text-muted'}
													>{resultText(auto)}</span
												>{:else}{p.text}{/if}{/each}{:else}<span class="text-muted"
											>{t('companion.auto_never')}</span
										>{/if}
								</dd>
								<dt>{t('companion.auto_last_import')}</dt>
								<dd class="companion-auto-import">
									{#if auto.last_import}{#each importLine as p, i (i)}{#if p.slot === 'version'}<Version
													version={auto.last_import}
												/>{:else if p.slot === 'date'}<span class="text-muted"
													><Time value={auto.last_import_at} /></span
												>{:else}{p.text}{/if}{/each}{:else}<span class="text-muted"
											>{t('companion.auto_never')}</span
										>{/if}
								</dd>
								{#if !requireApproval}
									<dt>{t('companion.auto_offered')}</dt>
									<dd class="companion-auto-offered">
										{#if auto.offered}<Version version={auto.offered} />{:else}<span class="text-muted"
												>{t('companion.auto_offered_none')}</span
											>{/if}
									</dd>
								{/if}
							</dl>

							<h3 id="companion-versions-title">{t('companion.versions_title')}</h3>
							<p class="section-note">{t('companion.versions_hint')}</p>
							{#if auto.versions?.length}
								<div class="table-scroll">
									<table class="data-table companion-versions" aria-labelledby="companion-versions-title">
										<thead>
											<tr>
												<th scope="col">{t('companion.versions_kind')}</th>
												<th scope="col">{t('companion.versions_version')}</th>
												<th scope="col" class="is-num">{t('companion.versions_count')}</th>
											</tr>
										</thead>
										<tbody>
											{#each auto.versions as row, i (i)}
												<tr>
													<td>{kindLabel(row.kind)}</td>
													<td><Version version={row.version} empty={t('companion.version_unknown')} /></td>
													<td class="is-num">{formatNumber(row.count ?? 0)}</td>
												</tr>
											{/each}
										</tbody>
									</table>
								</div>
							{:else}
								<p class="text-muted">{t('companion.versions_empty')}</p>
							{/if}
						{/if}
					</section>
				{/if}

				{#if canImport}
					<div id="companion-rollout">
						<CompanionRollout />
					</div>
				{/if}

				<section class="section" aria-labelledby="companion-steps-title">
					<div class="section-head"><h2 id="companion-steps-title">{t('companion.steps_title')}</h2></div>
					<Steps items={[t('companion.step1'), t('companion.step2'), t('companion.step3'), step4]} />
					{#if can('enrollment.approve')}
						<div class="form-actions">
							<Button flush href={link('/devices/add?tab=pairing&pair=1')} icon="pin" class="companion-pair"
								>{t('companion.pair_activate')}</Button
							>
						</div>
					{/if}
				</section>
			</div>

			<aside class="page-side" aria-label={t('companion.side_label')}>
				<section class="section" aria-labelledby="companion-links-title">
					<div class="section-head"><h2 id="companion-links-title">{t('companion.get_title')}</h2></div>
					<p class="section-note">{t('companion.portal_hint')}</p>
					<span class="portal-field"><ValueField value={portal} label={t('companion.portal_address')} /></span
					>
					<div {@attach externalLinks}>
						<RowList>
							<ListRow
								href={link('/portal')}
								title={t('companion.get_portal')}
								sub={t('companion.portal_open_hint')}
								chevron={false}
								end={externalMark}
							/>
							<ListRow
								href={GITHUB_RELEASES}
								title={t('companion.get_github')}
								sub={t('companion.note_no_build')}
								chevron={false}
								end={externalMark}
							/>
						</RowList>
					</div>
				</section>

				<section class="section" aria-labelledby="companion-branding-title">
					<div class="section-head">
						<h2 id="companion-branding-title">{t('companion.branding_title')}</h2>
					</div>
					<p class="section-note">{t('companion.branding_body')}</p>
					{#if can('branding.edit')}
						<p class="branding-link">
							<a href={link('/settings?tab=brand#client-app')}>{t('nav.client_branding')}</a>
						</p>
					{/if}
				</section>
			</aside>
		</div>
	</div>
{/if}

<style>
	/* Beside the side column; in one column (below 1200 px) as wide as the
	   lists that follow from the side column */
	@media (min-width: 1200px) {
		.companion-release,
		.companion-auto-facts {
			max-width: 880px;
		}
	}
	.companion-auto h3 {
		margin: var(--space-4) 0 0;
	}
	.companion-page :global(.steps) {
		max-width: var(--measure);
	}
	.form-actions {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2) var(--space-3);
	}
	.branding-link {
		margin: 0;
	}
	/* The import options: left-aligned rows under the Import action */
	.companion-options {
		display: flex;
		flex-direction: column;
		gap: var(--space-4);
		max-width: 880px;
	}
	.companion-options .option,
	.companion-keep {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
		min-width: 0;
	}
	.option-label {
		font-weight: var(--strong);
	}
	.companion-options .choices {
		display: flex;
		flex-direction: column;
		gap: var(--space-1);
		margin: 0;
		padding: 0;
		border: 0;
		min-width: 0;
	}
	.option-field {
		display: flex;
		min-width: 0;
	}
	.companion-options p,
	.companion-keep p {
		margin: 0;
	}
	.companion-waiting {
		margin: 0;
	}
	#companion-rollout {
		scroll-margin-top: var(--space-5);
	}
	.portal-field {
		display: flex;
		min-width: 0;
	}

	/* Wide screens: the installers and the setup steps sit side by side */
	@media (min-width: 1800px) {
		.companion-page .page-main {
			display: grid;
			grid-template-columns: repeat(2, minmax(0, 1fr));
			gap: var(--space-6) var(--space-7);
			align-items: start;
		}
		#companion-rollout {
			grid-column: 1 / -1;
		}
	}
</style>
