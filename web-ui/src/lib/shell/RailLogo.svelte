<!--
  NeoDesk's logo in the kit's frame (the rail, and the top bar of a page
  that takes the whole window), from Settings › Appearance: NeoDesk's mark,
  the first two letters of a text logo, an uploaded SVG or picture (its dark
  variant while the page is dark) or a Material Symbols icon. The link
  around it names the install.
-->
<script lang="ts">
	import { session } from '#lib/state/session.svelte.ts';
	import Icon from '#lib/ui/Icon.svelte';
	import { brandingExtras } from './api.ts';
	import BrandLogo from './BrandLogo.svelte';
	import { logoAddress, logoPicture } from './logo.ts';

	let { dark }: { dark: boolean } = $props();

	const OTHER_LOGOS = new Set(['text', 'svg', 'image', 'icon']);
	const branding = $derived(session.raw ? brandingExtras(session.raw.branding) : null);
	const logoType = $derived(branding?.logo_type || session.raw?.branding.logo_type || 'default');
	const svgSrc = $derived(
		branding?.logo_svg && /^\s*<svg[\s>]/i.test(branding.logo_svg)
			? `data:image/svg+xml;charset=utf-8,${encodeURIComponent(branding.logo_svg)}`
			: ''
	);
	const imgSrc = $derived(logoAddress(branding?.logo_url));
</script>

{#if !OTHER_LOGOS.has(logoType)}
	<BrandLogo mark name={session.appName} />
{:else if logoType === 'text' && branding?.logo_text}
	<span class="logo-monogram" aria-hidden="true">{branding.logo_text.trim().slice(0, 2).toUpperCase()}</span>
{:else if logoType === 'svg' && svgSrc}
	<img class="logo-img" src={logoPicture(svgSrc, branding?.logo_dark_url, dark)} alt="" />
{:else if logoType === 'image' && imgSrc}
	<img class="logo-img" src={logoPicture(imgSrc, branding?.logo_dark_url, dark)} alt="" />
{:else if logoType === 'icon' || branding}
	<Icon name={branding?.logo_icon || 'dns'} class="logo-icon" />
{:else}
	<BrandLogo mark name={session.appName} />
{/if}

<style>
	:global(.brand-logo-mark) {
		width: 28px;
		height: 28px;
	}
	.logo-img {
		display: block;
		max-width: 48px;
		height: 28px;
		object-fit: contain;
	}
	:global(.logo-icon) {
		color: var(--accent);
		font-size: 24px;
	}
	.logo-monogram {
		display: inline-grid;
		place-items: center;
		width: 28px;
		height: 28px;
		border-radius: var(--radius);
		background: var(--ui-fill);
		color: var(--text);
		font-size: var(--text-xs);
		font-weight: 700;
		letter-spacing: -0.02em;
	}
</style>
