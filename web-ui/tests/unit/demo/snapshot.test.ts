// @vitest-environment node
/**
 * The recorded demo answers the bootstrap as the app expects it, in every
 * language, and the policies of every organization: a field the app newly
 * requires fails here until the snapshot is recorded again
 * (scripts/demo/README.md).
 */
import fs from 'node:fs';
import zlib from 'node:zlib';
import * as v from 'valibot';
import { expect, test } from 'vitest';
import { Bootstrap } from '#lib/api/console.ts';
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
