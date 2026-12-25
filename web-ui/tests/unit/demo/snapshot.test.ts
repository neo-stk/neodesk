// @vitest-environment node
/**
 * The recorded demo answers the bootstrap as the app expects it, in every
 * language, and the policies of every organization: a field the app newly
 * requires fails here until the snapshot is recorded again
 * (scripts/demo/README.md). What waits for approval in it can be approved.
 */
import fs from 'node:fs';
import zlib from 'node:zlib';
import * as v from 'valibot';
import { expect, test } from 'vitest';
import { Bootstrap } from '#lib/api/console.ts';
import { DemoResponder } from '#lib/demo/responder.ts';
import { DemoStore, type DemoData } from '#lib/demo/store.ts';
import { Policies, ResolvedPolicies } from '#lib/api/policies.ts';

const { answers } = JSON.parse(
	zlib.gunzipSync(fs.readFileSync('demo/snapshot.json.gz')).toString('utf8')
) as {
	answers: Record<string, { body: unknown }>;
};

test('the demo snapshot has the policies of every organization', () => {
	const { organizations } = answers['/api/panel/org']?.body as { organizations: { id: string }[] };
	expect(organizations).not.toEqual([]);
	for (const { id } of organizations) {
		const path = `/api/panel/policies/${id}`;
		expect(v.safeParse(Policies, answers[path]?.body).success, path).toBe(true);
		expect(v.safeParse(ResolvedPolicies, answers[`${path}/resolved`]?.body).success, path).toBe(true);
		expect(answers[`${path}/audit`], path).toBeDefined();
	}
});

test("the demo snapshot's bootstrap answers fit the app's schema", () => {
	const paths = Object.keys(answers).filter((p) => p.split('?')[0] === '/api/console/bootstrap');
	expect(paths).toContain('/api/console/bootstrap');
	const misfits = paths.flatMap((path) => {
		const parsed = v.safeParse(Bootstrap, answers[path]?.body);
		return parsed.success
			? []
			: [`${path}: ${v.flatten(parsed.issues).root ?? JSON.stringify(v.flatten(parsed.issues).nested)}`];
	});
	expect(misfits).toEqual([]);
});

test("the Mac's service key and the Companion release that wait can be approved", () => {
	const store = new DemoStore();
	store.load({ capturedAt: Date.now(), answers } as unknown as DemoData);
	const responder = new DemoResponder(store);
	const send = (method: string, path: string, body: unknown = null) =>
		responder.handle({ method, path, search: '', body }).body as Record<string, unknown>;

	const [key] = send('GET', '/api/onboard/service-keys').keys as { device_id: string; fingerprint: string }[];
	expect(key).toBeDefined();
	send('POST', '/api/onboard/service-keys/approve', { keys: [`${key?.device_id}=${key?.fingerprint}`] });
	expect(send('GET', '/api/onboard/service-keys').keys).toEqual([]);
	expect(send('GET', `/api/devices/${key?.device_id}`).data).toMatchObject({
		service_key: { approved: { fingerprint: key?.fingerprint } }
	});

	const { groups, approved_tag: before } = send('GET', '/api/companion-releases/rollout');
	const pilot = (groups as { name: string; tag: string }[]).find((g) => g.name === 'pilot');
	expect(pilot?.tag).not.toBe(before);
	send('PUT', '/api/companion-releases/rollout', {
		action: 'promote',
		tag: pilot?.tag,
		expected_tag: before
	});
	expect(send('GET', '/api/companion-releases/source')).toMatchObject({ approved_tag: pilot?.tag });
	// The Companions without a group get it now
	const after = send('GET', '/api/companion-releases/rollout').groups as { name: string }[];
	expect(after.find((g) => g.name === '')).toMatchObject({ tag: pilot?.tag, results: { pending: 2 } });
});
