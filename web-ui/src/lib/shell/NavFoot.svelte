<!--
  The line under the entry list: the install's footer text from Settings ›
  Appearance, and "Powered by NeoDesk" with the version unless the install
  may hide it and did (the server decides, bootstrap branding).
-->
<script lang="ts">
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { session } from '#lib/state/session.svelte.ts';
	import { REPO_URL } from '#lib/util/links.ts';
	import { brandingExtras } from './api.ts';
	import BrandLogo from './BrandLogo.svelte';

	const branding = $derived(session.raw ? brandingExtras(session.raw.branding) : null);
	const showPoweredBy = $derived(branding ? branding.show_powered_by : true);
	const footerText = $derived(branding?.footer_text ?? '');
	const poweredBy = $derived(`${t('branding.powered_by')} NeoDesk`);
</script>

{#if footerText || showPoweredBy}
	<div class="nav-foot">
		{#if footerText}<span class="footer-custom">{footerText}</span>{/if}
		{#if showPoweredBy}
			<div class="powered-row">
				<a
					class="powered-by"
					href={REPO_URL}
					target="_blank"
					rel="noopener noreferrer"
					title={poweredBy}
					aria-label={poweredBy}
				>
					<BrandLogo />
				</a>
				{#if session.appVersion}<span class="powered-version" dir="ltr">{session.appVersion}</span>{/if}
			</div>
		{/if}
	</div>
{/if}

<style>
	.nav-foot {
		display: flex;
		flex-direction: column;
		gap: 4px;
	}
	.footer-custom {
		overflow-wrap: anywhere;
	}
	.powered-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		min-height: 22px;
	}
	.powered-by {
		display: flex;
		align-items: center;
		color: var(--text);
		text-decoration: none;
	}
	.powered-by :global(.brand-logo-full) {
		width: auto;
		height: 15px;
	}
	.powered-version {
		flex: none;
		font-variant-numeric: tabular-nums;
	}
	.powered-by:hover {
		opacity: 0.8;
	}
</style>
