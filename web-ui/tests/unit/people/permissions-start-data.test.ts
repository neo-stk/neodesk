// @vitest-environment node
/**
 * The console's start data (the bootstrap) carries the permissions of
 * UIPermissions and LaterUIPermissions (console/access/permissions.go)
 * the account holds; can() finds every other permission missing, so only
 * super admins pass it (#620). Every permission the web app names in its
 * code must therefore be on one of the two lists. The role editor
 * (lib/people/permissions.ts) lists every permission to grant it and is
 * not a check; translation keys that happen to look like a permission
 * (t('mesh.files')) are left out too.
 */
import fs from 'node:fs';
import path from 'node:path';
import { expect, test } from 'vitest';

const root = path.resolve(__dirname, '../../..');
const server = path.resolve(root, '../neodesk-server');

/** Every permission the server knows: the Perm constants of auth/permissions.go */
function catalog(): Set<string> {
	const source = fs.readFileSync(path.join(server, 'auth/permissions.go'), 'utf8');
	return new Set([...source.matchAll(/\bPerm\w+\s*=\s*"([a-z_]+\.[a-z_]+)"/g)].map((m) => m[1] ?? ''));
}

/** The permissions the start data can carry */
function sent(): Set<string> {
	const source = fs.readFileSync(path.join(server, 'console/access/permissions.go'), 'utf8');
	const out = new Set<string>();
	for (const name of ['UIPermissions', 'LaterUIPermissions']) {
		const block = source.match(new RegExp(`var ${name} = \\[\\]string\\{([\\s\\S]*?)\\n\\}`));
		expect(block, `${name} in console/access/permissions.go`).not.toBeNull();
		for (const m of (block?.[1] ?? '').replace(/\/\/.*$/gm, '').matchAll(/"([a-z_.]+)"/g))
			out.add(m[1] ?? '');
	}
	return out;
}

/** Permission names in the web app's code, with the files that name them */
function asked(known: Set<string>): Map<string, string[]> {
	const out = new Map<string, string[]>();
	const editor = path.join('lib', 'people', 'permissions.ts');
	const walk = (dir: string) => {
		for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
			const full = path.join(dir, entry.name);
			if (entry.isDirectory()) {
				walk(full);
				continue;
			}
			if (!/\.(ts|js|svelte)$/.test(entry.name)) continue;
			const rel = path.relative(path.join(root, 'src'), full);
			if (rel === editor) continue;
			const source = fs.readFileSync(full, 'utf8');
			for (const m of source.matchAll(/(\b(?:t|tf)\(\s*)?['"`]([a-z_]+\.[a-z_]+)['"`]/g)) {
				const name = m[2];
				if (m[1] || !name || !known.has(name)) continue;
				out.set(name, [...new Set([...(out.get(name) ?? []), rel])]);
			}
		}
	};
	walk(path.join(root, 'src'));
	return out;
}

test('the start data carries every permission the web app checks', () => {
	const known = catalog();
	expect(known.size).toBeGreaterThan(50);
	const carried = sent();
	const missing = [...asked(known)]
		.filter(([p]) => !carried.has(p))
		.map(([p, files]) => `${p} (${files.join(', ')})`);
	expect(missing, 'add these to LaterUIPermissions in console/access/permissions.go').toEqual([]);
});

test('the check sees the permissions it should', () => {
	const found = asked(catalog());
	for (const p of ['agent.files', 'device.shell', 'server.config', 'audit.verify'])
		expect(found.has(p), p).toBe(true);
	// The role editor's list alone does not count
	expect(found.has('agent.terminal')).toBe(false);
});
