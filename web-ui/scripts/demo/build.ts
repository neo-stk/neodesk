/* eslint-disable no-console -- a command-line tool that reports its progress */
/**
 * Puts the demo's data next to a demo build (ND_DEMO=1 npm run build):
 *
 *   node scripts/demo/build.ts [demo/snapshot.json.gz] [build]
 *
 * From the recording (crawl.ts) it writes
 * - build/demo/data.json: the API answers the demo's responder replays
 * - build/demo/strings/<lang>.json: this tree's strings for each recorded
 *   language, with the demo's own (strings.json)
 * - the server's own files the pages load by address (the boot script,
 *   branding.css, flags, OS icons, avatars), at their paths
 *
 * and tidies the recording on the way: the demo runs this tree's version and
 * finds no newer one, the test accounts go, devices get
 * addresses that look like a real network, the test instance's name, Docker
 * addresses and the sample company's servers become the demo's (hosts.ts), and
 * the boot script starts no requests of its own (the demo's responder isn't
 * running yet when it runs).
 */
import fs from 'node:fs';
import path from 'node:path';
import zlib from 'node:zlib';
import { forbiddenAnswers, forbiddenInBuild } from './contents.ts';
import { DEMO_HOST, DOCKER_ADDRESS, SAMPLE_HOST, TEST_HOST } from './hosts.ts';

type Obj = Record<string, unknown>;
interface Answer {
	status: number;
	type: string;
	body: unknown;
}

const SRC = process.argv[2] ?? 'demo/snapshot.json.gz';
const OUT = process.argv[3] ?? 'build';

const raw = fs.readFileSync(SRC);
const snap = JSON.parse((SRC.endsWith('.gz') ? zlib.gunzipSync(raw) : raw).toString('utf8')) as {
	capturedAt: number;
	answers: Record<string, Answer>;
};
const { capturedAt, answers } = snap;

// The demo is public: nothing is written from a recording with a backup or a key in it
const refused = forbiddenAnswers(answers);
if (refused.length)
	throw new Error(
		`the recording must not be published: ${refused.join(', ')}. Leave the route out in crawl.ts and record again`
	);

/* ── Tidy ── */

const isObj = (v: unknown): v is Obj => !!v && typeof v === 'object' && !Array.isArray(v);
/** Accounts the test stack makes for its own tests */
const testAccount = (o: unknown) => isObj(o) && typeof o.username === 'string' && /^e2e_/.test(o.username);

function hash(s: unknown): number {
	let h = 2166136261;
	for (const c of String(s)) h = Math.imul(h ^ c.charCodeAt(0), 16777619) >>> 0;
	return h;
}
/** An address on one of the sample company's sites, the same for a device every time */
function addressFor(id: unknown): string {
	const h = hash(id);
	const nets = ['192.168.10', '192.168.20', '10.40.1', '172.16.8'];
	return `${nets[h % nets.length]}.${20 + ((h >>> 8) % 200)}`;
}
const LOOPBACK = /^(127\.0\.0\.1|::1|::ffff:127\.0\.0\.1)$/;
/** The test instance's console address: the demo's on the console's default port, plain HTTP as recorded */
const TEST_CONSOLE = new RegExp(String.raw`https?://(?:${TEST_HOST.source}):5000`, 'g');

/** The version of this tree, which the demo shows instead of the recorded one */
const VERSION = fs.readFileSync(new URL('../../../VERSION', import.meta.url), 'utf8').trim();
const bodyOf = (key: string) => (isObj(answers[key]?.body) ? answers[key].body : {});
const RECORDED = bodyOf('/api/auth/login-page').app_version;
if (typeof RECORDED !== 'string' || !RECORDED)
	throw new Error('the recording does not say its version (app_version of /api/auth/login-page)');

/** Update pages: the newest release is the version that runs */
function upToDate(body: unknown): unknown {
	const d = isObj(body) && isObj(body.data) ? body.data : null;
	if (!d) return body;
	const data: Obj = { ...d };
	if ('latest_version' in d)
		Object.assign(data, {
			latest_version: VERSION,
			release_tag: `v${VERSION}`,
			latest_message: `NeoDesk ${VERSION}`,
			compare_error: null
		});
	if ('issues' in d) data.issues = [];
	if (isObj(d.release)) data.release = { ...d.release, tag: `v${VERSION}`, version: VERSION };
	return { ...(body as Obj), data };
}

/** A text with the test instance's name, Docker addresses and the sample company's servers made the demo's */
function presentable(s: string): string {
	return s
		.replaceAll(RECORDED as string, VERSION)
		.replace(TEST_CONSOLE, `http://${DEMO_HOST}:3375`)
		.replace(TEST_HOST, DEMO_HOST)
		.replace(SAMPLE_HOST, DEMO_HOST)
		.replace(DOCKER_ADDRESS, (ip) => addressFor(ip));
}
const IDS = ['id', 'device_id', 'deviceId', 'peer_id', 'peerId', 'hostname'];

function tidy(v: unknown, owner?: unknown): unknown {
	if (typeof v === 'string') return presentable(v);
	if (Array.isArray(v)) return v.filter((x) => !testAccount(x)).map((x) => tidy(x, owner));
	if (!isObj(v)) return v;
	const ownId = IDS.map((k) => v[k]).find((x) => x !== undefined && x !== null && x !== '') ?? owner;
	const out: Obj = {};
	for (const [k, x] of Object.entries(v)) {
		if (typeof x === 'string' && LOOPBACK.test(x) && ownId !== undefined) out[k] = addressFor(ownId);
		else out[k] = tidy(x, ownId);
	}
	return out;
}

/* ── Write ── */

const write = (rel: string, data: string | Buffer) => {
	const file = path.join(OUT, rel);
	fs.mkdirSync(path.dirname(file), { recursive: true });
	fs.writeFileSync(file, data);
};

/** The demo's own strings (the bar, the sign-in hint), under demo.* in each language */
const DEMO_STRINGS = JSON.parse(
	fs.readFileSync(new URL('./strings.json', import.meta.url), 'utf8')
) as Record<string, Obj>;

/** The strings the server of this tree sends; the recording may be older than the pages */
const LANG = new URL('../../../neodesk-server/console/static/files/lang/', import.meta.url);
const treeStrings = (code: string) =>
	JSON.parse(fs.readFileSync(new URL(`${code}.json`, LANG), 'utf8')) as Obj;

const data: Record<string, Answer> = {};
let files = 0;
let strings = 0;
for (const [key, a] of Object.entries(answers)) {
	const p = key.split('?')[0] ?? key;
	const body = isObj(a.body) ? a.body : null;
	if (/\/users\/\d+\b/.test(p) && testAccount(body?.data ?? body?.user ?? body)) continue;
	const lang = /^\/api\/console\/strings\/([\w-]+)$/.exec(p);
	if (lang) {
		const code = lang[1] ?? 'en';
		if (a.status === 200 && body) {
			write(
				`demo/strings/${code}.json`,
				JSON.stringify({ ...treeStrings(code), demo: DEMO_STRINGS[code] ?? DEMO_STRINGS.en })
			);
			strings++;
		}
		continue;
	}
	if (p === '/console-boot.js') {
		// No early requests: the demo's responder answers them once the app runs
		const boot = presentable(String(a.body))
			.replace(/\n\s*window\.__ND_BOOT__\.strings = fetch\([^;]*\);/, '')
			.replace(/\n\s*if \(!isPublic\) window\.__ND_BOOT__\.session = fetch\([^;]*\);/, '');
		if (/fetch\(/.test(boot))
			throw new Error('console-boot.js still starts a request; update the patterns in build.ts');
		write('console-boot.js', boot);
		files++;
		continue;
	}
	if (p.startsWith('/api/') && /json/.test(a.type)) {
		data[key] = { ...a, body: tidy(p.startsWith('/api/settings/updates/') ? upToDate(a.body) : a.body) };
		continue;
	}
	// Files the pages load by address (<img src>, <link href>); API files stay in the data too
	if (a.status === 200) {
		// A text file (an agent's settings) may name the test instance too; an image never does
		const file =
			body && typeof body.base64 === 'string'
				? Buffer.from(presentable(Buffer.from(body.base64, 'base64').toString('latin1')), 'latin1')
				: presentable(String(a.body));
		write(p.replace(/^\//, ''), file);
		files++;
		if (p.startsWith('/api/'))
			data[key] = { ...a, body: typeof file === 'string' ? file : { base64: file.toString('base64') } };
	}
}

write('demo/data.json', JSON.stringify({ capturedAt, answers: data }));
// Whatever way it came in, also from an earlier build in the same folder
const left = forbiddenInBuild(OUT);
if (left.length) throw new Error(`do not publish ${OUT}: ${left.join(', ')}`);
console.log(`demo: ${Object.keys(data).length} answers, ${strings} languages, ${files} files in ${OUT}`);
