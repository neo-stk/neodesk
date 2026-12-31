<!--
  Settings › Branding › Client app (#client-app; the page /client-branding
  before, which leads here): the support contact that NeoDesk clients and
  Companions show. Its fields are part of the Branding tab's draft
  ("client." fields of AppearanceForm), so the tab's one save bar lists and
  saves them with the rest (POST /api/client-branding for these). The
  product name, the accent colour, the logo and the square icon are the
  tab's own fields, which the save gives the client app too (MergedClient);
  the client's stored values of them stay in the draft without a row, so a
  save that leaves them alone sends them back as they are. A preview
  (ClientAppPreview) follows the fields as people type: in the tab's side
  column from 1200 px, at the end of the group below that. Clients pick
  changes up when they next check in.

  Needs branding.edit (both calls): without it the group is left out.
-->
<script module lang="ts">
	import type { BrandingIcon, BrandingLogo } from '#lib/api/clientBranding.ts';

	export const CLIENT = 'client.';

	export interface ClientValues {
		'client.company_name': string;
		'client.support_contact': string;
		'client.phone': string;
		'client.email': string;
		'client.website': string;
		'client.accent_color': string;
		'client.logo': Partial<BrandingLogo> | null;
		'client.icon': Partial<BrandingIcon> | null;
	}
</script>

<script lang="ts">
	import { formatBytes } from '#lib/i18n/format.ts';
	import { getClientBranding, saveClientBranding, type ClientBranding } from '#lib/api/clientBranding.ts';
	import { DEFAULT_ACCENT, brandingPayload, isHex, savedAt } from '#lib/clients/branding.ts';
	import { around } from '#lib/clients/text.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import Input from '#lib/ui/Input.svelte';
	import States from '#lib/ui/States.svelte';
	import Time from '#lib/ui/Time.svelte';
	import SettingRow from '#lib/ui/settings/SettingRow.svelte';
	import SettingsGroup from '#lib/ui/settings/SettingsGroup.svelte';
	import { inWords } from '#lib/ui/settings/draft.svelte.ts';
	import type { AppearanceForm } from './appearance-form.svelte.ts';
	import ClientAppPreview from './ClientAppPreview.svelte';

	let { form }: { form: AppearanceForm } = $props();

	const allowed = can('branding.edit');
	const draft = $derived(form.draft);
	const values = $derived(form.draft.values as unknown as ClientValues);
	const setValue = (field: keyof ClientValues, value: unknown) =>
		((form.draft.values as Record<string, unknown>)[field] = value);

	function valuesOf(b: ClientBranding): ClientValues {
		return {
			'client.company_name': b.company_name,
			'client.support_contact': b.support_contact,
			'client.phone': b.phone,
			'client.email': b.email,
			'client.website': b.website,
			'client.accent_color': b.accent_color || DEFAULT_ACCENT,
			'client.logo': b.logo && (b.logo.data_base64 || b.logo.url) ? { ...b.logo } : null,
			'client.icon': b.icon?.data_base64 ? { ...b.icon } : null
		};
	}

	let revision = $state('');
	let loaded = $state(false);
	// The fields are in the draft once the stored values are (register): until
	// then they are disabled, as loading would replace what was typed, and
	// after a failed load a save would not send them
	let ready = $state(false);
	let loadError = $state<string | null>(null);

	const of = (what: string) => `${t('settings.branding.client_app')}: ${what}`;
	const pictureWords = (v: unknown) => {
		const logo = v as Partial<BrandingLogo> | null;
		if (!logo) return inWords(null);
		const bytes = Math.round(((logo.data_base64?.length ?? 0) * 3) / 4);
		return logo.data_base64
			? tf('settings.brand.picture_size', 'Picture, {size}', { size: formatBytes(bytes) })
			: (logo.url ?? inWords(null));
	};

	function register(b: ClientBranding) {
		form.addPart(
			{
				prefix: CLIENT,
				// An empty accent gives the clients the default one
				check: (v, merged) => {
					const accent = merged.accent_color ?? String(v['client.accent_color'] ?? '');
					return accent === '' || isHex(accent) ? null : t('client_branding.accent_invalid');
				},
				save: async (v, before, merged) => {
					const now = v as unknown as ClientValues;
					// What the tab's own fields give the client app goes into the draft
					// before it is sent: when this save fails after the appearance was
					// stored, they stay listed as unsaved and the next Save sends them
					if (merged.company_name !== undefined) setValue('client.company_name', merged.company_name);
					if (merged.accent_color !== undefined)
						setValue('client.accent_color', merged.accent_color || DEFAULT_ACCENT);
					// A removed logo or icon is none in the draft: the next Save clears it again
					const logo = merged.clear_logo ? null : (merged.logo ?? now['client.logo']);
					if (merged.logo || merged.clear_logo) setValue('client.logo', logo);
					const icon = merged.clear_icon ? null : (merged.icon ?? now['client.icon']);
					if (merged.icon || merged.clear_icon) setValue('client.icon', icon);
					const body = {
						company_name: merged.company_name ?? now['client.company_name'],
						support_contact: now['client.support_contact'],
						phone: now['client.phone'],
						email: now['client.email'],
						website: now['client.website'],
						accent_color: merged.accent_color ?? now['client.accent_color'],
						logo,
						clearLogo: !logo && !!before['client.logo'],
						icon,
						clearIcon: !icon && !!before['client.icon']
					};
					const saved = await saveClientBranding(brandingPayload(body)).catch((err: unknown) => {
						throw new Error(
							`${t('client_branding.save_failed')} ${err instanceof Error ? err.message : ''}`.trim()
						);
					});
					revision = saved.revision;
				}
			},
			{ ...valuesOf(b) },
			{
				'client.company_name': { label: of(t('client_branding.company_name')) },
				'client.support_contact': { label: of(t('client_branding.support_contact')) },
				'client.phone': { label: of(t('client_branding.phone')) },
				'client.email': { label: of(t('client_branding.email')) },
				'client.website': { label: of(t('client_branding.website')) },
				'client.accent_color': { label: of(t('client_branding.accent_color')) },
				'client.logo': { label: of(t('client_branding.logo')), format: pictureWords },
				'client.icon': { label: of(t('branding.icon')), format: pictureWords }
			}
		);
	}

	async function load(): Promise<void> {
		if (!allowed) return;
		try {
			const b = await getClientBranding();
			revision = b.revision;
			register(b);
			ready = true;
			loadError = null;
		} catch (err) {
			loadError = `${t('client_branding.load_failed')} ${err instanceof Error ? err.message : ''}`.trim();
		} finally {
			loaded = true;
		}
	}

	$effect(() => {
		void load();
	});

	const undo = $derived(tf('settings.appearance.undo_change', 'Undo change'));
	const edit = (field: keyof ClientValues) => ({
		changed: draft.isChanged(field),
		onreset: draft.isChanged(field) ? () => draft.reset(field) : undefined,
		resetLabel: undo
	});
	const text = (field: keyof ClientValues) => String(values[field] ?? '');

	const saved = $derived(savedAt(revision));
</script>

{#if allowed}
	<SettingsGroup
		id="client-app"
		title={t('settings.branding.client_app')}
		description={t('client_branding.page_description')}
		consequence={t('client_branding.effect')}
		class="client-branding-page"
	>
		{#snippet note()}
			{#if loadError}
				<States kind="error" message={loadError} onretry={() => void load()} />
			{/if}
			<p class="cb-revision">
				{#if saved}{@const [pre, post] = around(t('client_branding.last_saved'), '{date}')}{pre}<Time
						value={saved}
					/>{post}{:else if loaded && !loadError}{tf(
						'client_branding.defaults_in_use',
						'Nothing saved here yet: clients show the values below until you save your own.'
					)}{/if}
			</p>
		{/snippet}
		<h3 class="cb-sub" id="cb-contact-title">{t('client_branding.contact_title')}</h3>
		<SettingRow
			id="client-app-support"
			label={t('client_branding.support_contact')}
			help={t('client_branding.support_hint')}
			{...edit('client.support_contact')}
		>
			{#snippet control(f)}<Input
					id={f.id}
					describedby={f.describedby}
					disabled={!ready}
					maxlength={256}
					class="wide-44"
					bind:value={() => text('client.support_contact'), (x) => setValue('client.support_contact', x)}
				/>{/snippet}
		</SettingRow>
		<SettingRow
			id="client-app-phone"
			label={t('client_branding.phone')}
			help={t('client_branding.contact_note')}
			{...edit('client.phone')}
		>
			{#snippet control(f)}<Input
					id={f.id}
					describedby={f.describedby}
					disabled={!ready}
					type="tel"
					maxlength={256}
					dir="ltr"
					class="wide-44"
					bind:value={() => text('client.phone'), (x) => setValue('client.phone', x)}
				/>{/snippet}
		</SettingRow>
		<SettingRow id="client-app-email" label={t('client_branding.email')} {...edit('client.email')}>
			{#snippet control(f)}<Input
					id={f.id}
					describedby={f.describedby}
					disabled={!ready}
					type="email"
					maxlength={256}
					dir="ltr"
					class="wide-44"
					bind:value={() => text('client.email'), (x) => setValue('client.email', x)}
				/>{/snippet}
		</SettingRow>
		<SettingRow
			id="client-app-website"
			label={t('client_branding.website')}
			help={tf('settings.brand.website_help', 'A full address, for example https://example.com.')}
			{...edit('client.website')}
		>
			{#snippet control(f)}<Input
					id={f.id}
					describedby={f.describedby}
					disabled={!ready}
					type="url"
					maxlength={512}
					dir="ltr"
					class="wide-44"
					bind:value={() => text('client.website'), (x) => setValue('client.website', x)}
				/>{/snippet}
		</SettingRow>

		<ClientAppPreview {form} place="group" />
	</SettingsGroup>
{/if}

<style>
	.cb-sub {
		margin: var(--space-4) 0 0;
		padding: 0 var(--row-pad-x) var(--space-1);
		font-size: var(--text-sm);
		font-weight: var(--strong);
		color: var(--text-muted);
	}
	.cb-revision {
		margin: 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.cb-revision:empty {
		display: none;
	}
	:global(.client-branding-page .wide-44) {
		max-width: 44ch;
	}
</style>
