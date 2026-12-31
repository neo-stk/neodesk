/**
 * Maintainer-only: rebuild the console's self-hosted Material Symbols
 * subset. Nothing in the server or the console runs it.
 *
 * Usage (in web-ui, Node 22.18 or newer runs TypeScript as it is; Python 3
 * with fonttools and brotli for the font itself):
 *   node scripts/update-material-symbols.ts
 *
 * The icon names come from scripts/icon-names.ts, which scans the console
 * (src and kit/src/lib) and the icons the server sends it (the navigation
 * in neodesk-server/console/access/nav.go). Its header says which ways of
 * writing a name it reads. Names Material Symbols doesn't have are
 * reported and left out. The font is built by
 * scripts/build-material-symbols.py from the pinned source (the commit and
 * SHA-256 are there), which also writes MATERIAL_SYMBOLS_VERSION.txt and the
 * ?v= cache busters in src/lib/brand/brand.css and src/app.html.
 * tests/unit/icons.test.ts and icon-font.test.ts check the result.
 */
/* eslint-disable no-console -- a command-line tool that reports its progress */

import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { collectCandidateIcons } from './icon-names.ts';

const UI = path.join(path.dirname(fileURLToPath(import.meta.url)), '..');
const BUILD = path.join(UI, 'scripts', 'build-material-symbols.py');
const CACHE = path.join(UI, 'scripts', '.cache');

const names = path.join(CACHE, 'console-icon-names.txt');
fs.mkdirSync(CACHE, { recursive: true });
fs.writeFileSync(
	names,
	[...collectCandidateIcons()].map(([name, files]) => `${name} ${[...files].join(', ')}\n`).join('')
);
const python = process.env.PYTHON || (process.platform === 'win32' ? 'python' : 'python3');
const run = spawnSync(python, [BUILD, '--names', names], { cwd: UI, stdio: 'inherit' });
if (run.status !== 0) throw new Error(`${path.basename(BUILD)} failed (exit ${run.status})`);
console.log('Done. Review the font and the version file, then commit them with the CSS and app.html.');
