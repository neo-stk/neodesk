// Draws the README's pictures in the look of neode.sk's home page: blue is you, lime is the
// person you help, teal is the session you share, and the large cursors show who clicks.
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
const out = path.resolve(src, '..');
const site = process.argv[2];
if (!site) {
	console.error('Usage: node docs/assets/readme/src/make.ts <checkout of neo-stk/neodesk-website>');
	process.exit(2);
}
const require = createRequire(path.resolve(src, '../../../../web-ui/package.json'));
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');

const data = (file: string, type: string) => `data:${type};base64,${fs.readFileSync(file).toString('base64')}`;
const YOU = '#58a6ff';
const THEY = '#a3e635';
const BOTH = '#3fd0c4';
const SPLIT = `linear-gradient(90deg, ${YOU} 50%, ${THEY} 50%)`;

/** A large cursor with its tip at x, y */
const cursor = (fill: string, x: number, y: number, width: number) =>
	`<svg viewBox=".5 .5 59 89" style="left:${x}px;top:${y}px;width:${width}px;overflow:visible"><path fill="${fill}" stroke="#141616" stroke-width="${width > 70 ? 3.6 : 5}" stroke-linejoin="round" d="M3 3v72l17-15 11 27 14-6-11-26h23z"/></svg>`;
/** A window: its picture cut to w by h from the top */
const shot = (file: string, theme: string, x: number, y: number, w: number, h: number) =>
	`<div class="shot" style="left:${x}px;top:${y}px;width:${w}px;height:${h}px"><img src="${data(path.join(site, 'content', `${file}-${theme}.png`), 'image/png')}"></div>`;

interface Picture {
	height: number;
	background: string;
	body: (theme: string) => string;
	/** Without windows it looks the same in both themes */
	oneTheme?: boolean;
}

const PICTURES: Record<string, Picture> = {
	hero: {
		height: 300,
		background: SPLIT,
		oneTheme: true,
		body: () =>
			`<img src="${data(path.join(src, 'logo-mono-on-blue.svg'), 'image/svg+xml')}" style="left:32px;top:26px;height:30px">` +
			`<h1>Your own remote<br>desktop server</h1>${cursor(THEY, 40, 104, 88)}${cursor(YOU, 706, 128, 88)}`
	},
	link: {
		height: 540,
		background: SPLIT,
		body: (t) =>
			shot('home/link', t, 44, 44, 330, 440) +
			shot('screenshots/quick-support-consent-app', t, 456, 44, 330, 440) +
			cursor(YOU, 314, 173, 52) +
			cursor(THEY, 640, 424, 52)
	},
	session: {
		height: 470,
		background: BOTH,
		body: (t) => shot('home/session', t, 36, 40, 758, 389.5) + cursor(YOU, 352, 250, 88)
	},
	tickets: {
		height: 540,
		background: SPLIT,
		body: (t) =>
			shot('home/tickets', t, 44, 44, 330, 436) +
			shot('screenshots/companion-ticket-form', t, 456, 44, 330, 436) +
			cursor(YOU, 179, 279, 52) +
			cursor(THEY, 736, 214, 52)
	}
};

const browser = await chromium.launch(
	process.env.PLAYWRIGHT_CHROMIUM ? { executablePath: process.env.PLAYWRIGHT_CHROMIUM } : {}
);
const page = await browser.newPage({ deviceScaleFactor: 2 });
for (const [name, picture] of Object.entries(PICTURES)) {
	await page.setViewportSize({ width: 830, height: picture.height });
	for (const theme of picture.oneTheme ? [''] : ['dark', 'light']) {
		await page.setContent(`<style>
@font-face { font-family: "Funnel Display"; src: url("${data(path.join(src, 'FunnelDisplay-Bold.ttf'), 'font/ttf')}"); font-weight: 700; }
* { margin: 0; }
body { position: relative; width: 830px; height: ${picture.height}px; overflow: hidden; background: ${picture.background}; color: #141616; }
svg, body > img, .shot { position: absolute; }
.shot { overflow: hidden; border-radius: 9px; }
.shot img { display: block; width: 100%; }
h1 { position: absolute; top: 92px; width: 100%; text-align: center; font: 700 62px/1.02 "Funnel Display"; letter-spacing: -0.045em; }
</style>${picture.body(theme)}`);
		await page.evaluate(() => document.fonts.ready);
		await page.screenshot({ path: path.join(out, `${name}${theme && `-${theme}`}.png`) });
	}
}
await browser.close();
