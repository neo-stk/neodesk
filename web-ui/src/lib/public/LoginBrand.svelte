<!--
  The logo above the sign-in form (views/login.ejs): the NeoDesk logo,
  the admin's text logo (its second line under the first), an icon, SVG or
  image logo with the name next to it, or the name alone. An admin's SVG is shown as a picture (data URL), where it
  can't run anything; image addresses must be on this server or http(s).
-->
<script lang="ts">
	import BrandLogo from '#lib/shell/BrandLogo.svelte';
	import { logoAddress, logoPicture, logoSvg } from '#lib/shell/logo.ts';
	import { theme } from '#lib/state/theme.svelte.ts';
	import Icon from '#lib/ui/Icon.svelte';
	import type { LoginBranding } from '#lib/api/signin.ts';

	let { branding, appName }: { branding: LoginBranding; appName: string } = $props();

	const svgSrc = $derived(logoSvg(branding.logo_svg));
	const imgSrc = $derived(logoAddress(branding.logo_url));
	// The logo for dark backgrounds in place of a picture logo while the page is dark
	const dark = $derived(theme.shown === 'dark');
</script>

<div class="login-brand">
	{#if branding.logo_type === 'default'}
		<BrandLogo name={appName} />
	{:else if branding.logo_type === 'text' && branding.logo_text}
		<span class={['brand-text-logo', branding.logo_text_accent && 'has-second-line']}
			><span>{branding.logo_text}</span>{#if branding.logo_text_accent}<span class="brand-text-accent"
					>{branding.logo_text_accent}</span
				>{/if}</span
		>
	{:else if branding.logo_type === 'icon'}
		<Icon name={branding.logo_icon || 'dns'} /><span class="login-logo-text">{appName}</span>
	{:else if branding.logo_type === 'svg' && svgSrc}
		<img class="login-logo-img" src={logoPicture(svgSrc, branding.logo_dark_url, dark)} alt="" /><span
			class="login-logo-text">{appName}</span
		>
	{:else if branding.logo_type === 'image' && imgSrc}
		<img class="login-logo-img" src={logoPicture(imgSrc, branding.logo_dark_url, dark)} alt="" /><span
			class="login-logo-text">{appName}</span
		>
	{:else}
		<span class="login-logo-text">{appName}</span>
	{/if}
</div>

<style>
	.login-brand {
		display: flex;
		align-items: center;
		gap: var(--space-2);
		min-height: 28px;
		margin-bottom: var(--space-6);
		font-weight: 700;
	}
	/* The NeoDesk logo 28 px high, as on the old page */
	.login-brand > :global(.brand-logo-full) {
		width: auto;
		height: 28px;
	}
	.login-brand > :global(.brand-logo-mark) {
		width: 28px;
		height: 28px;
	}
	.login-logo-img {
		display: block;
		width: auto;
		height: 28px;
	}
	.brand-text-logo.has-second-line {
		display: inline-flex;
		flex-direction: column;
		line-height: 1.15;
	}
	.brand-text-accent {
		color: var(--accent);
	}
	.has-second-line .brand-text-accent {
		font-size: var(--text-sm);
		font-weight: 600;
	}
	.login-brand > :global(.material-icons) {
		color: var(--accent);
	}
</style>
