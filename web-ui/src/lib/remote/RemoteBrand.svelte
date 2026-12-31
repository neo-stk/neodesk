<!--
  The console's logo on the remote client's pages, as Settings › Appearance
  sets it: the NeoDesk logo, text with an accent, an SVG (shown as a
  picture, so it can't run anything) or an image, with the app name.
  Same rules as the shell's sidebar logo.
-->
<script lang="ts">
	import BrandLogo from '#lib/shell/BrandLogo.svelte';
	import { logoImage } from '#lib/shell/logo.ts';
	import { theme } from '#lib/state/theme.svelte.ts';
	import Icon from '#lib/ui/Icon.svelte';
	import type { PublicBranding } from '#lib/api/remote.ts';

	let { appName, branding }: { appName: string; branding: Partial<PublicBranding> | null } = $props();

	const OTHER = new Set(['text', 'svg', 'image', 'icon']);
	const type = $derived(branding?.logo_type || 'default');
	// The logo for dark backgrounds in place of a picture logo while the page is dark
	const dark = $derived(theme.shown === 'dark');
	const picture = $derived(logoImage(branding, dark));
</script>

<span class="remote-brand">
	{#if !OTHER.has(type)}
		<BrandLogo name={appName} />
	{:else if type === 'text' && branding?.logo_text}
		<span class="logo-text"
			>{branding.logo_text}{#if branding.logo_text_accent}<span class="logo-accent"
					>{branding.logo_text_accent}</span
				>{/if}</span
		>
	{:else if picture}
		<img class="logo-img" src={picture} alt="" /><span class="logo-name">{appName}</span>
	{:else}
		<Icon name={branding?.logo_icon || 'dns'} /><span class="logo-name">{appName}</span>
	{/if}
</span>

<style>
	.remote-brand {
		display: inline-flex;
		align-items: center;
		gap: var(--space-2);
		min-width: 0;
		color: var(--text);
		font-weight: 600;
	}
	.remote-brand :global(.brand-logo-full) {
		height: 20px;
		width: auto;
	}
	.remote-brand :global(.brand-logo-mark) {
		height: 24px;
		width: 24px;
	}
	.logo-img {
		max-height: 24px;
		max-width: 120px;
	}
	.logo-accent {
		color: var(--accent);
	}
	.logo-name {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
</style>
