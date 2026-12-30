<!--
  Translations (/languages, server.config): how complete each language
  file is, and every text of one language next to English (#<code> opens
  that language; Back and the browser's back return to the list). Read
  only: the language files are built into the console, or read from
  CONSOLE_LANG_DIR (or CONSOLE_STATIC_DIR/lang) when that is set. Old page:
  views/languages.ejs, public/js/languages.js.
  The one settings template (SettingsPage, full width, no save line: the
  page only shows): it says where your own language is changed (Your
  account › Preferences) and what the statuses mean (PATTERN.md rules 5
  and 10).
-->
<script lang="ts">
	import { tick, untrack } from 'svelte';
	import { page } from '$app/state';
	import { getMissing, getTexts, listLanguages, type LanguageRow, type Missing } from '#lib/api/languages.ts';
	import { formatWords, formatNumber, formatPercent, languageName } from '#lib/i18n/format.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import {
		SHOW_LIMIT,
		buildRows,
		clampCoverage,
		codeFromHash,
		filterRows,
		languageStatus,
		missingAreas,
		showsReviewNote,
		type TextFilter,
		type TextRow
	} from '#lib/settings-b/languages.ts';
	import { onRefresh } from '#lib/shell/page.svelte.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import CountLine from '#lib/ui/CountLine.svelte';
	import Empty from '#lib/ui/Empty.svelte';
	import Facts, { type Fact } from '#lib/ui/Facts.svelte';
	import LangFlag from '#lib/ui/LangFlag.svelte';
	import ListRow from '#lib/ui/ListRow.svelte';
	import Meter from '#lib/ui/Meter.svelte';
	import RowList from '#lib/ui/RowList.svelte';
	import SearchField from '#lib/ui/SearchField.svelte';
	import SegmentedFilter from '#lib/ui/SegmentedFilter.svelte';
	import States from '#lib/ui/States.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Table from '#lib/ui/Table.svelte';
	import Toolbar from '#lib/ui/Toolbar.svelte';
	import ValueCopy from '#lib/ui/ValueCopy.svelte';
	import SettingsPage from '#lib/settings/SettingsPage.svelte';
	import type { Column } from '#lib/ui/table.ts';

	const allowed = can('server.config');

	// ── All languages ──
	let languages = $state.raw<LanguageRow[]>([]);
	let refKeyCount = $state(0);
	let listState = $state<'loading' | 'ready' | 'error'>('loading');

	async function loadLanguages() {
		// A refresh keeps the list on screen until the new one is in
		if (listState !== 'ready') listState = 'loading';
		try {
			const data = await listLanguages();
			languages = data.languages;
			refKeyCount = data.ref_key_count ?? 0;
			listState = 'ready';
		} catch {
			listState = 'error';
		}
	}

	const nameOf = (l: Pick<LanguageRow, 'code' | 'name'>) => languageName(l.code, l.name ?? '');

	/**
	 * The legend names the reference languages: the server compares every
	 * file with the keys of English and Polish together and keeps both from
	 * being deleted (console/i18n/languages.go), so Polish shows that status too
	 */
	const legend = $derived.by(() => {
		const refs = languages.filter((l) => l.is_reference).map(nameOf);
		const review = tf(
			'languages.status_review_legend',
			'Needs review: the file is marked as not yet checked by a person.'
		);
		if (!refs.length)
			return tf(
				'languages.status_legend',
				'Reference language: the files the others are compared with. Needs review: the file is marked as not yet checked by a person.'
			);
		const names = formatWords(refs);
		return `${tf(
			'languages.reference_legend',
			"Reference language: {names}. Every other file is checked against their texts, and they can't be deleted.",
			{ names }
		)} ${review}`;
	});
	const reviewCount = $derived(languages.filter((l) => l.needs_review).length);

	// ── One language ──
	// The language in the address. Links the router follows (Show texts, All
	// languages) change page.url; a #code set here, Back and Forward fire
	// hashchange or popstate, which the router may not see.
	let hash = $derived(page.url.hash);
	$effect(() => {
		const sync = () => (hash = location.hash);
		sync();
		window.addEventListener('hashchange', sync);
		window.addEventListener('popstate', sync);
		return () => {
			window.removeEventListener('hashchange', sync);
			window.removeEventListener('popstate', sync);
		};
	});
	const code = $derived(codeFromHash(hash));
	interface Detail {
		code: string;
		rows: TextRow[];
		missingKnown: boolean;
	}
	let detail = $state.raw<Detail | null>(null);
	let detailState = $state<'loading' | 'ready' | 'error'>('loading');
	let query = $state('');
	let filter = $state<TextFilter>('all');
	let request = 0;
	let titleEl = $state<HTMLElement | null>(null);
	let lastOpened: string | null = null;

	const lang = $derived<LanguageRow>(
		languages.find((l) => l.code === code) ?? {
			code: code ?? '',
			name: code ?? '',
			native: '',
			rtl: false,
			needs_review: false,
			is_reference: false,
			total_keys: 0,
			missing_keys: 0,
			extra_keys: 0,
			empty_keys: 0,
			untranslated_keys: 0,
			coverage_percent: null,
			error: null
		}
	);

	async function openDetail(c: string) {
		const req = ++request;
		// A refresh of the open language keeps its texts on screen until the new ones are in
		if (!(detailState === 'ready' && detail?.code === c)) detailState = 'loading';
		try {
			const [en, own, missing] = await Promise.all([
				getTexts('en'),
				c === 'en' ? Promise.resolve(null) : getTexts(c),
				c === 'en'
					? Promise.resolve<Missing>({ missing: [], untranslated: [] })
					: getMissing(c).catch(() => null)
			]);
			if (req !== request) return;
			detail = { code: c, rows: buildRows(en, own, missing), missingKnown: !!missing };
			detailState = 'ready';
		} catch {
			if (req !== request) return;
			detail = null;
			detailState = 'error';
		}
	}

	// The address decides what is shown; a different language starts with all its texts
	$effect(() => {
		if (!allowed) return;
		const c = code;
		if (!c) {
			if (lastOpened) {
				const back = lastOpened;
				lastOpened = null;
				void tick().then(() =>
					document.querySelector<HTMLElement>(`[data-key="${CSS.escape(back)}"] .row-open`)?.focus()
				);
			}
			return;
		}
		if (c !== lastOpened) {
			query = '';
			filter = 'all';
			lastOpened = c;
			void openDetail(c);
			void tick().then(() => titleEl?.focus());
		}
	});

	$effect(() => {
		if (!allowed) return;
		// It reads the list's state, which it changes itself
		untrack(() => void loadLanguages());
		return onRefresh(() => {
			void loadLanguages();
			if (code) void openDetail(code);
		});
	});

	function show(c: string) {
		location.hash = encodeURIComponent(c);
	}

	function showArea(area: string) {
		query = `${area}.`;
		filter = 'missing';
	}

	const matching = $derived(detail ? filterRows(detail.rows, filter, query) : []);
	const shown = $derived(matching.slice(0, SHOW_LIMIT));
	const areas = $derived(detail ? missingAreas(detail.rows) : []);
	const isEn = $derived(code === 'en');
	const total = $derived(refKeyCount || lang.total_keys || 0);

	const summary = $derived<Fact[]>([
		{ label: t('languages.col_status'), value: statusCell },
		...(!lang.is_reference && lang.coverage_percent !== null
			? [
					{ label: t('languages.col_coverage'), value: coverageFact },
					{ label: t('languages.col_missing'), value: missingFact },
					...(lang.empty_keys
						? [{ label: t('languages.summary_empty'), value: formatNumber(lang.empty_keys) }]
						: [])
				]
			: []),
		{ label: t('languages.summary_direction'), value: lang.rtl ? t('languages.rtl') : t('languages.ltr') },
		{ label: t('languages.summary_file'), value: fileFact }
	]);

	const listColumns: Column<LanguageRow>[] = [
		{ id: 'language', label: t('languages.col_language'), cell: languageCell, primary: true },
		{ id: 'native', label: t('languages.col_native'), cell: nativeCell, class: 'col-native' },
		{ id: 'coverage', label: t('languages.col_coverage'), cell: coverageCell, class: 'col-coverage' },
		{ id: 'status', label: t('languages.col_status'), cell: statusRowCell },
		{
			id: 'missing',
			label: t('languages.col_missing'),
			cell: missingCell,
			align: 'num',
			class: 'col-missing'
		},
		{ id: 'actions', label: t('common.actions'), labelHidden: true, cell: actionsCell, align: 'actions' }
	];

	const textColumns = $derived<Column<TextRow>[]>([
		{ id: 'key', label: t('languages.col_key'), cell: keyCell, class: 'col-key' },
		{ id: 'en', label: t('languages.col_english'), cell: enCell },
		...(isEn ? [] : [{ id: 'own', label: nameOf(lang), cell: ownCell }])
	]);
</script>

{#snippet languageCell(l: LanguageRow)}
	<span class="lang-cell">
		<span class="flag"><LangFlag code={l.code} /></span>
		<span><span class="lang-name">{nameOf(l)}</span><span class="cell-sub">{l.code}</span></span>
	</span>
{/snippet}
{#snippet nativeCell(l: LanguageRow)}
	<span lang={l.code} dir={l.rtl ? 'rtl' : 'ltr'}>{l.native}</span>
	{#if l.rtl}<span class="cell-sub">{t('languages.rtl')}</span>{/if}
{/snippet}
{#snippet coverageCell(l: LanguageRow)}
	{@const cov = clampCoverage(l.coverage_percent)}
	<Meter value={cov} high={cov < 100 ? 0 : 101} full={101} text={formatPercent(cov)} />
{/snippet}
{#snippet statusRowCell(l: LanguageRow)}
	{@const st = languageStatus(l)}
	<Status tone={st.tone} label={t(st.key)} />
	{#if showsReviewNote(l)}<span class="cell-sub">{t('languages.status_review')}</span>{/if}
{/snippet}
{#snippet missingCell(l: LanguageRow)}
	{#if l.is_reference}<Empty />{:else}{formatNumber(l.missing_keys)}{/if}
	{#if (l.untranslated_keys ?? 0) > 0}<span class="cell-sub"
			>{t('languages.untranslated_count', { n: formatNumber(l.untranslated_keys) })}</span
		>{/if}
	{#if (l.extra_keys ?? 0) > 0}<span class="cell-sub"
			>{t('languages.extra_count', { n: formatNumber(l.extra_keys) })}</span
		>{/if}
{/snippet}

{#snippet actionsCell(l: LanguageRow)}
	<Button
		size="sm"
		href={`#${encodeURIComponent(l.code)}`}
		aria-label={t('languages.show_texts_for', { language: nameOf(l) })}>{t('languages.show_texts')}</Button
	>
{/snippet}

{#snippet keyCell(r: TextRow)}<code>{r.key}</code>{/snippet}
{#snippet enCell(r: TextRow)}<span lang="en" dir="ltr">{r.en}</span>{/snippet}
{#snippet ownCell(r: TextRow)}
	{#if r.missing}
		<Status tone="warning" label={t('languages.missing_text')} />
	{:else if r.untranslated}
		<span lang="en" dir="ltr">{r.value}</span>
		<span class="cell-sub"><Status tone="warning" label={t('languages.untranslated_text')} /></span>
	{:else}
		<span lang={code} dir={lang.rtl ? 'rtl' : 'ltr'}>{r.value}</span>
	{/if}
{/snippet}

{#snippet statusCell()}
	{@const st = languageStatus(lang)}
	<Status tone={st.tone} label={t(st.key)} />
{/snippet}
{#snippet coverageFact()}
	{@const cov = clampCoverage(lang.coverage_percent)}
	<span class="side-value">
		<Meter value={cov} high={cov < 100 ? 0 : 101} full={101} text={formatPercent(cov)} />
		<span class="cell-sub"
			>{t('languages.summary_translated', {
				done: formatNumber(Math.max(0, total - (lang.missing_keys ?? 0) - (lang.untranslated_keys ?? 0))),
				total: formatNumber(total)
			})}</span
		>
	</span>
{/snippet}
{#snippet missingFact()}
	<span class="side-value">
		<span>{formatNumber(lang.missing_keys)}</span>
		{#if (lang.untranslated_keys ?? 0) > 0}<span class="cell-sub"
				>{t('languages.untranslated_count', { n: formatNumber(lang.untranslated_keys) })}</span
			>{/if}
		{#if (lang.extra_keys ?? 0) > 0}<span class="cell-sub"
				>{t('languages.extra_count', { n: formatNumber(lang.extra_keys) })}</span
			>{/if}
	</span>
{/snippet}
{#snippet fileFact()}<ValueCopy value={`lang/${lang.code}.json`} copy={false} />{/snippet}

<SettingsPage
	id="languages"
	wide
	saveModel="none"
	title={t('nav.languages')}
	description={tf(
		'languages.page_purpose',
		'How complete each translation of the console is, and every text next to the English one.'
	)}
>
	<div class="languages-page">
		{#if !code}
			<!-- Its line is kept while the list loads, so the table doesn't move down -->
			<div class="count-line-row">
				{#if listState === 'ready' && languages.length}
					<CountLine
						text={t('languages.count_line')}
						values={{ total: languages.length, review: reviewCount, keys: refKeyCount }}
					/>
				{/if}
			</div>
		{/if}
		<p class="page-note">
			{tf(
				'languages.page_only_shows',
				'This page only shows the language files. They are built into the console, unless CONSOLE_LANG_DIR or CONSOLE_STATIC_DIR points to a folder of your own. To change the language you see, open'
			)}
			<a href={link('/account#preferences-language')}
				>{tf('languages.page_own_link', 'Your account › Preferences')}</a
			>.
		</p>
		{#if !code}
			<section class="section" id="lang-grid" aria-label={t('nav.languages')}>
				<Table
					rows={languages}
					columns={listColumns}
					key={(l) => l.code}
					label={t('nav.languages')}
					loading={listState === 'loading'}
					loadingText={t('languages.loading')}
					error={listState === 'error' ? t('languages.load_error') : null}
					onretry={() => void loadLanguages()}
					emptyText={t('languages.no_languages')}
					onrowclick={(l) => show(l.code)}
					class="languages-table"
				/>
				<!-- What the Status column's words mean, under the table they explain -->
				<p class="status-legend">{legend}</p>
			</section>
		{:else}
			<section class="section lang-detail" aria-labelledby="lang-detail-title">
				<p><a class="back" href={page.url.pathname + page.url.search}>{t('languages.back')}</a></p>
				<h2 id="lang-detail-title" tabindex="-1" bind:this={titleEl}>{nameOf(lang)} ({code})</h2>
				<p class="section-note">
					{t('languages.detail_note', { language: nameOf(lang), file: `lang/${code}.json` })}
				</p>

				<div class="page-cols">
					<div class="page-main">
						<Toolbar>
							{#snippet search()}
								<SearchField
									label={t('languages.search_texts')}
									placeholder={t('languages.search_texts')}
									bind:value={query}
								/>
							{/snippet}
							<SegmentedFilter
								label={t('languages.col_status')}
								options={[
									{ value: 'all' as const, label: t('languages.filter_all') },
									{ value: 'missing' as const, label: t('languages.filter_missing') }
								]}
								bind:value={filter}
							/>
						</Toolbar>
						{#if detailState === 'loading'}
							<States kind="loading" message={t('languages.detail_loading')} />
						{:else if detailState === 'error'}
							<States
								kind="error"
								message={t('languages.detail_error')}
								retryLabel={t('languages.try_again')}
								onretry={() => code && void openDetail(code)}
							/>
						{:else if detail}
							<p class="count-line" role="status">
								<CountLine
									text={!query.trim() && filter === 'all'
										? t('languages.detail_total')
										: t('languages.detail_matches')}
									values={{ n: matching.length }}
								/>
								{#if matching.length > SHOW_LIMIT}{t('languages.detail_limit', {
										n: formatNumber(SHOW_LIMIT)
									})}{/if}
								{#if !detail.missingKnown}{t('languages.missing_unknown')}{/if}
							</p>
							{#if !matching.length}
								<States
									message={filter === 'missing' && !query.trim()
										? t('languages.none_missing')
										: t('languages.no_match')}
								/>
							{:else}
								<Table
									rows={shown}
									columns={textColumns}
									key={(r) => r.key}
									label={t('languages.col_key')}
									class={isEn ? 'texts-table is-single' : 'texts-table'}
								/>
							{/if}
						{/if}
					</div>

					<aside class="page-side is-sticky" aria-labelledby="lang-summary-title">
						<section class="section" aria-labelledby="lang-summary-title">
							<h3 id="lang-summary-title">{t('languages.summary_title')}</h3>
							<Facts items={summary} />
						</section>
						{#if !lang.is_reference && !isEn}
							<section class="section" aria-labelledby="lang-areas-title">
								<h3 id="lang-areas-title">{t('languages.areas_title')}</h3>
								<p class="section-note">{t('languages.areas_note')}</p>
								{#if detailState === 'loading'}
									<States kind="loading" message={t('languages.detail_loading')} />
								{:else if detail && !detail.missingKnown}
									<States message={t('languages.missing_unknown')} />
								{:else if detail && !areas.length}
									<States message={t('languages.none_missing')} />
								{:else if detail}
									<RowList>
										{#each areas as a (a.area)}
											<ListRow title={a.area} sub={t('languages.area_count', { n: formatNumber(a.count) })}>
												{#snippet end()}
													<Button
														size="sm"
														aria-label={`${t('languages.show_texts')}: ${a.area}`}
														onclick={() => showArea(a.area)}>{t('languages.show_texts')}</Button
													>
												{/snippet}
											</ListRow>
										{/each}
									</RowList>
								{/if}
							</section>
						{/if}
					</aside>
				</div>
			</section>
		{/if}
	</div>
</SettingsPage>

<style>
	.page-note,
	.status-legend {
		margin: 0 0 var(--space-4);
		max-width: var(--measure);
		color: var(--text-muted);
	}
	.status-legend {
		font-size: var(--text-sm);
	}
	.lang-cell {
		display: inline-flex;
		align-items: center;
		gap: var(--space-2);
	}
	.flag {
		display: inline-flex;
		flex: none;
		width: 20px;
	}
	.lang-name {
		font-weight: var(--strong);
	}
	.cell-sub {
		display: block;
		color: var(--text-muted);
		font-size: var(--text-sm);
		font-weight: 400;
	}
	.side-value {
		display: flex;
		flex-direction: column;
		gap: 2px;
		min-width: 0;
	}
	.back {
		display: inline-flex;
		align-items: center;
		min-height: var(--control-h-sm);
	}
	.lang-detail > h2:focus {
		outline: none;
	}
	.count-line {
		color: var(--text-muted);
	}
	.count-line-row {
		min-height: 1.5em;
		margin-bottom: var(--space-1);
	}
	.status-legend {
		margin: var(--space-3) 0 0;
	}
	.languages-page :global(.languages-table .col-coverage) {
		width: 220px;
		min-width: 160px;
	}
	/* A narrower page (a laptop beside the menu): the native name leaves the
	   row and the bar gives up some room, so Show texts stays in view */
	@container page (max-width: 799px) {
		.languages-page :global(.languages-table .col-native) {
			display: none;
		}
		.languages-page :global(.languages-table .col-coverage) {
			width: 160px;
		}
	}
	.languages-page :global(.texts-table td) {
		vertical-align: top;
		overflow-wrap: anywhere;
	}
	.languages-page :global(.texts-table .col-key) {
		width: 28%;
		min-width: 180px;
	}
	.languages-page :global(.texts-table .col-key code) {
		color: var(--text-muted);
		font-size: var(--text-sm);
		overflow-wrap: anywhere;
	}
	/* Side column of one language: label above value */
	.languages-page :global(.page-side .facts) {
		grid-template-columns: minmax(0, 1fr);
	}
	.languages-page :global(.page-side .facts > dt) {
		min-height: 0;
		padding-bottom: 0;
		border-bottom: 0;
		font-size: var(--text-sm);
	}
	.languages-page :global(.page-side .facts > dd) {
		min-height: 0;
		padding-top: var(--space-1);
	}
	@media (pointer: coarse) {
		.back {
			min-height: 44px;
		}
		/* The language name opens the row: a 44 px target on touch (the whole row opens too) */
		.languages-page :global(.languages-table .row-open) {
			min-height: 44px;
		}
	}
	/* Phones: language, how much is translated, status; the row opens the texts */
	@media (max-width: 640px) {
		.languages-page :global(.languages-table :is(.col-native, .col-missing, .actions, .meter-bar)) {
			display: none;
		}
		.languages-page :global(.languages-table .col-coverage) {
			width: auto;
			min-width: 0;
		}
		/* The key on its own line above the two texts */
		.languages-page :global(.texts-table tr) {
			display: grid;
			grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
			border-bottom: 1px solid var(--rule);
		}
		.languages-page :global(.texts-table :is(th, td)) {
			height: auto;
			border-bottom: 0;
		}
		.languages-page :global(.texts-table .col-key) {
			grid-column: 1 / -1;
			width: auto;
			min-width: 0;
			padding-bottom: 0;
		}
		.languages-page :global(.texts-table thead .col-key) {
			display: none;
		}
		.languages-page :global(.texts-table.is-single tr) {
			grid-template-columns: minmax(0, 1fr);
		}
	}
</style>
