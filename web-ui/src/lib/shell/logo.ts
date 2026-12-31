/**
 * The picture of a logo of the branding, shared by the sidebar, the
 * sign-in page and the remote pages: an address the console may load, and
 * the logo for dark backgrounds (logo_dark_url) in place of the picture logo
 * while the page shows dark. Tested in tests/unit/shell/logo.test.ts.
 */

/** A logo address the pages load: one on this server or an http(s) address; anything else is '' */
export function logoAddress(url: string | null | undefined): string {
	return url && /^(\/(?!\/)|https?:\/\/)/i.test(url) ? url : '';
}

/**
 * The picture a picture logo (an image or an SVG) shows: the logo for dark
 * backgrounds while the page is dark and there is one, the logo otherwise
 */
export function logoPicture(own: string, darkUrl: string | null | undefined, dark: boolean): string {
	const darkSrc = logoAddress(darkUrl);
	return dark && darkSrc ? darkSrc : own;
}

/** An uploaded SVG as the address of a picture, where it can't run anything; '' for anything else */
export function logoSvg(svg: string | null | undefined): string {
	return svg && /^\s*<svg[\s>]/i.test(svg)
		? `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`
		: '';
}

/** The picture an SVG or image logo shows; '' for another kind of logo or one that can't be shown */
export function logoImage(
	b:
		| { logo_type?: string | null; logo_svg?: string; logo_url?: string; logo_dark_url?: string }
		| null
		| undefined,
	dark: boolean
): string {
	const own =
		b?.logo_type === 'svg' ? logoSvg(b.logo_svg) : b?.logo_type === 'image' ? logoAddress(b.logo_url) : '';
	return own && logoPicture(own, b?.logo_dark_url, dark);
}
