// @vitest-environment node
/**
 * The recorded demo answers the bootstrap as the app expects it, in every
 * language: a field the app newly requires fails here until the snapshot is
 * recorded again (scripts/demo/README.md).
 */
import fs from 'node:fs';
import zlib from 'node:zlib';
import * as v from 'valibot';
import { expect, test } from 'vitest';
import { Bootstrap } from '#lib/api/console.ts';

test("the demo snapshot's bootstrap answers fit the app's schema", () => {
	const { answers } = JSON.parse(
		zlib.gunzipSync(fs.readFileSync('demo/snapshot.json.gz')).toString('utf8')
	) as {
		answers: Record<string, { body: unknown }>;
	};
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
