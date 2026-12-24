<!--
  Your account › Preferences (#preferences): the theme of this browser
  (Console default follows Settings › Appearance; Light and Dark are this
  browser's own), the console language of the account, how it reads
  dates, times and numbers (Formats, Clock, with a preview line) and its
  time zone, and the accessibility panel. Language, Formats, Clock and
  time zone are kept on the account and apply at once; the PDF the
  console writes for the person follows them too.
  Settings rows: name and help left, the control right on a wide page;
  the theme's three choices side by side, one click each. The account
  menu has the same three under
  Preferences. Settings › Appearance › Theme is the console's default for
  everyone, which is something else.
-->
<script lang="ts">
	import { saveOwnPrefs, type OwnPrefs } from '#lib/api/users.ts';
	import {
		browserTimeZone,
		formatBytes,
		formatDateTime,
		formatNumber,
		formatsChoices,
		formatsExample,
		resolveFormats,
		timeZones
	} from '#lib/i18n/format.ts';
	import { i18n, t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { CLOCKS, formatPrefs, setFormatPrefs, type Clock } from '#lib/i18n/prefs.svelte.ts';
	import { link } from '#lib/nav.ts';
	import { a11y, isDefault } from '#lib/shell/a11y.svelte.ts';
	import { chooseLanguage } from '#lib/shell/language.ts';
	import { can, session } from '#lib/state/session.svelte.ts';
	import { setTheme, theme, type ThemeChoice } from '#lib/state/theme.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Select from '#lib/ui/Select.svelte';
	import ChoiceSegments from '#lib/ui/settings/ChoiceSegments.svelte';
	import SettingRow from '#lib/ui/settings/SettingRow.svelte';
	import SettingsGroup from '#lib/ui/settings/SettingsGroup.svelte';
	import { minuteNow } from '#lib/ui/clock.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';

	const themes = $derived<{ value: ThemeChoice; label: string }[]>([
		{ value: 'default', label: t('theme.console_default') },
		{ value: 'light', label: t('theme.light') },
		{ value: 'dark', label: t('theme.dark') }
	]);
	const languages = $derived(
		i18n.available.map((l) => ({ value: l.code, label: l.native || l.name || l.code }))
	);
	const a11yOn = $derived(!isDefault(a11y.settings));

	/** The console default (Settings › Appearance) in words */
	const consoleTheme = $derived(
		theme.consoleMode === 'dark'
			? tf('theme.dark', 'Dark')
			: theme.consoleMode === 'light'
				? tf('theme.light', 'Light')
				: tf('account.theme_system', 'System (follows this device)')
	);
	const themeSource = $derived(
		theme.choice === 'default'
			? tf('account.theme_now_default', 'Now: {theme}, the console default.', { theme: consoleTheme })
			: tf('account.theme_now_own', 'Set in this browser. The console default is {theme}.', {
					theme: consoleTheme
				})
	);
	const mayOpenAppearance = $derived(can('server.config'));
	/** Writes are refused while an admin views the console as this account */
	const readOnly = $derived(!!session.impersonation);

	/* ── Formats, Clock, time zone: kept on the account, applied at once ── */

	const browserZone = browserTimeZone();
	const zones = $derived(
		timeZones({
			none: t('account.time_zone_auto', { zone: browserZone || 'UTC' }),
			current: formatPrefs.timeZone
		})
	);
	/** What Automatic resolves to in this browser */
	const autoFormats = $derived(
		resolveFormats('auto', typeof navigator === 'undefined' ? [] : navigator.languages, i18n.lang)
	);
	const formatsOptions = $derived([
		{
			value: 'auto',
			label: t('account.formats_choice', {
				name: t('account.formats_auto', { name: formatsChoices([autoFormats])[0]?.label ?? autoFormats }),
				example: formatsExample(autoFormats)
			})
		},
		...formatsChoices(formatPrefs.offered).map((c) => ({
			value: c.value,
			label: t('account.formats_choice', { name: c.label, example: c.example })
		}))
	]);
	const clocks = $derived(
		CLOCKS.map((c) => ({
			value: c,
			label:
				c === 'auto' ? t('account.automatic') : c === '12h' ? t('account.clock_12h') : t('account.clock_24h')
		}))
	);
	/** How dates, times and numbers read now: the preview line, a date and time, a number and a size */
	const preview = $derived([
		formatDateTime(minuteNow()),
		formatNumber(1234567.89),
		formatBytes(1_500_000_000)
	]);

	const SAVED: Record<keyof OwnPrefs, string> = {
		formats: 'account.formats_saved',
		clock: 'account.clock_saved',
		time_zone: 'account.time_zone_saved'
	};

	/** Save one preference: shown at once, put back when the server refuses it */
	async function save(change: Partial<OwnPrefs>) {
		const before: OwnPrefs = {
			formats: formatPrefs.formats,
			clock: formatPrefs.clock,
			time_zone: formatPrefs.timeZone
		};
		const apply = (p: Partial<OwnPrefs>) =>
			setFormatPrefs({ formats: p.formats, clock: p.clock, timeZone: p.time_zone });
		apply(change);
		try {
			await saveOwnPrefs(change);
			const key = Object.keys(change)[0] as keyof OwnPrefs;
			toast.success(t(SAVED[key]));
		} catch (err) {
			apply(before);
			toast.error(err instanceof Error && err.message ? err.message : t('account.prefs_failed'));
		}
	}
</script>

<SettingsGroup
	id="preferences"
	title={t('account.preferences')}
	description={tf('account.prefs_description', 'How the console looks and reads for you.')}
	consequence={`${tf('settings_ui.model_instant', 'Changes here apply at once, only for you.')} ${tf(
		'account.prefs_where',
		'Theme and accessibility stay in this browser. The language goes with your account to every device.'
	)}`}
>
	<!-- What applies now comes from Settings › Appearance unless this browser has its own: said under the theme, with the link -->
	<SettingRow
		id="preferences-theme"
		label={t('account.theme')}
		help={t('account.theme_note')}
		group
		source={{
			kind: theme.choice === 'default' ? 'inherited' : 'here',
			text: themeSource,
			href: mayOpenAppearance ? link('/settings?tab=branding') : undefined,
			linkLabel: tf('account.theme_source_link', 'Settings › Appearance'),
			visible: true
		}}
	>
		{#snippet control(f)}
			<ChoiceSegments
				id={f.id}
				labelledby={f.labelledby}
				describedby={f.describedby}
				options={themes}
				value={theme.choice}
				onchange={(v) => setTheme(v as ThemeChoice)}
			/>
		{/snippet}
	</SettingRow>
	<SettingRow id="preferences-language" label={t('settings.language')} help={t('account.language_note')}>
		{#snippet control(f)}
			<Select
				id={f.id}
				describedby={f.describedby}
				options={languages}
				value={i18n.lang}
				onchange={(e) => void chooseLanguage(e.currentTarget.value)}
			/>
		{/snippet}
	</SettingRow>
	<SettingRow id="preferences-formats" label={t('account.formats')} help={t('account.formats_note')}>
		{#snippet control(f)}
			<Select
				id={f.id}
				describedby={f.describedby}
				options={formatsOptions}
				value={formatPrefs.formats}
				disabled={readOnly}
				onchange={(e) => void save({ formats: e.currentTarget.value })}
			/>
		{/snippet}
	</SettingRow>
	<SettingRow id="preferences-clock" label={t('account.clock')} help={t('account.clock_note')}>
		{#snippet control(f)}
			<ChoiceSegments
				id={f.id}
				labelledby={f.labelledby}
				describedby={f.describedby}
				options={clocks}
				value={formatPrefs.clock}
				disabled={readOnly}
				onchange={(v) => void save({ clock: v as Clock })}
			/>
		{/snippet}
	</SettingRow>
	<SettingRow
		id="preferences-time-zone"
		label={t('users.time_zone')}
		help={formatPrefs.timeZone && browserZone && formatPrefs.timeZone !== browserZone
			? t('account.time_zone_note_browser', { zone: browserZone })
			: t('account.time_zone_note')}
	>
		{#snippet control(f)}
			<Select
				id={f.id}
				describedby={f.describedby}
				options={zones}
				value={formatPrefs.timeZone}
				disabled={readOnly}
				onchange={(e) => void save({ time_zone: e.currentTarget.value })}
			/>
		{/snippet}
	</SettingRow>
	<SettingRow
		id="preferences-preview"
		label={t('account.formats_preview')}
		help={t('account.formats_preview_note')}
	>
		{#snippet control(f)}
			<output id={f.id} class="formats-preview" aria-describedby={f.describedby}
				>{#each preview as part, i (i)}<span>{part}</span>{/each}</output
			>
		{/snippet}
	</SettingRow>
	<SettingRow
		id="preferences-accessibility"
		label={t('accessibility.title')}
		help={a11yOn ? t('account.accessibility_on') : t('account.accessibility_note')}
	>
		{#snippet control(f)}
			<!-- Its own words name it, not the row's label pointing at it -->
			<Button
				id={f.id}
				aria-label={t('account.accessibility_open')}
				aria-describedby={f.describedby}
				icon="accessibility_new"
				aria-haspopup="dialog"
				onclick={() => (a11y.open = true)}>{t('account.accessibility_open')}</Button
			>
		{/snippet}
	</SettingRow>
</SettingsGroup>

<style>
	.formats-preview {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-1) var(--space-4);
		font-variant-numeric: tabular-nums;
	}
</style>
