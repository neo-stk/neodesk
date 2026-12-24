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
		getAutoImport,
		importLatest,
		installerCount,
		listReleases,
		setAutoImportPaused,
		type AutoImport,
		type CompanionRelease
	} from '#lib/api/companion.ts';
	import NoAccess from '#lib/shell/NoAccess.svelte';
	import { importResult, isAdminRole, releaseError } from '#lib/clients/companion.ts';
	import { externalLinks } from '#lib/clients/links.ts';
	import { around, pieces } from '#lib/clients/text.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { has, t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import { onRefresh } from '#lib/shell/page.svelte.ts';
	import { can, session } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Icon from '#lib/ui/Icon.svelte';
	import ListRow from '#lib/ui/ListRow.svelte';
	import ReadOnlyHint from '#lib/ui/ReadOnlyHint.svelte';
	import RowList from '#lib/ui/RowList.svelte';
	import States from '#lib/ui/States.svelte';
	import Steps from '#lib/ui/Steps.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import Time from '#lib/ui/Time.svelte';
	import ValueField from '#lib/ui/ValueField.svelte';
	import Version from '#lib/ui/Version.svelte';
	import CompanionRollout from './CompanionRollout.svelte';

	const GITHUB_RELEASES = 'https://github.com/neo-stk/neodesk-client/releases';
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
			loadAuto()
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
			await importLatest();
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

					{#if canImport}
						<div class="form-actions">
							<Button
								variant="primary"
								busy={importing}
								class="companion-import"
								onclick={() => void runImport()}>{t('companion.sync_import')}</Button
							>
							<FormStatus message={status.message} tone={status.tone} />
						</div>
					{/if}
				</section>

				{#if canImport}
					<section class="section companion-auto" aria-labelledby="companion-auto-title">
						<div class="section-head"><h2 id="companion-auto-title">{t('companion.auto_title')}</h2></div>
						<p class="section-note">{t('companion.auto_hint', { hours })}</p>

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
								<dt>{t('companion.auto_offered')}</dt>
								<dd class="companion-auto-offered">
									{#if auto.offered}<Version version={auto.offered} />{:else}<span class="text-muted"
											>{t('companion.auto_offered_none')}</span
										>{/if}
								</dd>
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
					<CompanionRollout />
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
								href="/portal"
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
	}
</style>
