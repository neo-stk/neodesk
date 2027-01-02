// Draws the README's pictures: real windows on a transparent ground, with the cursors of
// neode.sk's home page. Blue is you, lime is the person you help.
//
//   node docs/assets/readme/src/make.ts <checkout of neo-stk/neodesk-website>
//
// The windows are the home page's own pictures (content/home, content/screenshots), so run
// it again when those change. Playwright comes from web-ui/node_modules, or from
// PLAYWRIGHT_MODULE; PLAYWRIGHT_CHROMIUM names a browser to use.
import fs from 'node:fs';
import path from 'node:path';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';

const src = path.dirname(fileURLToPath(import.meta.url));
const site = process.argv[2];
if (!site) {
	console.error('Usage: node docs/assets/readme/src/make.ts <checkout of neo-stk/neodesk-website>');
	process.exit(2);
}
const require = createRequire(path.resolve(src, '../../../../web-ui/package.json'));
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');

const YOU = '#58a6ff';
const THEY = '#a3e635';
/** The line around a window, seen on GitHub's dark and light page */
const EDGE: Record<string, string> = { dark: '#3d444d', light: '#d1d9e0' };

/** A cursor with its tip at x, y */
const cursor = (fill: string, x: number, y: number) =>
	`<svg viewBox=".5 .5 59 89" style="left:${x}px;top:${y}px"><path fill="${fill}" stroke="#141616" stroke-width="5" stroke-linejoin="round" d="M3 3v72l17-15 11 27 14-6-11-26h23z"/></svg>`;
/** A window: its picture cut to w by h from the top */
const shot = (file: string, theme: string, x: number, y: number, w: number, h: number) => {
	const png = fs.readFileSync(path.join(site, 'content', `${file}-${theme}.png`)).toString('base64');
	return `<div style="left:${x}px;top:${y}px;width:${w}px;height:${h}px;outline-color:${EDGE[theme]}"><img src="data:image/png;base64,${png}"></div>`;
};

const PICTURES: Record<string, { height: number; body: (theme: string) => string }> = {
	session: {
		height: 428,
		body: (t) => shot('home/session', t, 1, 1, 828, 425.5) + cursor(YOU, 352, 262)
	},
	link: {
		height: 424,
		body: (t) =>
			shot('home/link', t, 81, 1, 312, 416) +
			shot('screenshots/quick-support-consent-app', t, 437, 1, 312, 416) +
			cursor(YOU, 337, 124) +
			cursor(THEY, 611, 360)
	}
};

const browser = await chromium.launch(
	process.env.PLAYWRIGHT_CHROMIUM ? { executablePath: process.env.PLAYWRIGHT_CHROMIUM } : {}
);
const page = await browser.newPage({ deviceScaleFactor: 2 });
for (const [name, { height, body }] of Object.entries(PICTURES)) {
	await page.setViewportSize({ width: 830, height });
	for (const theme of ['dark', 'light']) {
		await page.setContent(
			`<style>* { margin: 0; } svg, div { position: absolute; } svg { width: 40px; overflow: visible; }
div { overflow: hidden; border-radius: 8px; outline: 1px solid; } img { display: block; width: 100%; }</style>${body(theme)}`
		);
		await page.screenshot({ path: path.resolve(src, '..', `${name}-${theme}.png`), omitBackground: true });
	}
}
await browser.close();
