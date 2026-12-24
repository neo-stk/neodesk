// The spec files of one CI shard, for playwright test:
//
//   node e2e/shards.ts <shard, from 1> <shards>
//
// times.json holds the seconds each spec took per browser. The files go to
// the shard with the least time so far, the longest first; one the file does
// not know counts 20 seconds. To refresh it from a green nightly run, which
// runs every spec in both browsers:
//
//   gh run download <run id> -R neo-stk/neodesk -p 'e2e-times-*' -D /tmp/e2e-times
//   node e2e/shards.ts times /tmp/e2e-times/*/e2e.json > e2e/times.json.new
//   mv e2e/times.json.new e2e/times.json
import fs from 'node:fs';

type Times = Record<string, Record<string, number>>;
type Suite = {
	specs?: { file: string; tests: { projectName: string; results: { duration: number }[] }[] }[];
	suites?: Suite[];
};

const here = import.meta.dirname;
const [shard, ...rest] = process.argv.slice(2);

if (shard === 'times') {
	const times: Times = {};
	const add = (suite: Suite): void => {
		for (const spec of suite.specs ?? [])
			for (const test of spec.tests) {
				const file = (times[spec.file] ??= {});
				for (const r of test.results)
					file[test.projectName] = (file[test.projectName] ?? 0) + r.duration / 1000;
			}
		suite.suites?.forEach(add);
	};
	for (const file of rest)
		(JSON.parse(fs.readFileSync(file, 'utf8')) as { suites: Suite[] }).suites.forEach(add);
	const rounded = Object.entries(times)
		.sort(([a], [b]) => (a < b ? -1 : 1))
		.map(([file, t]) => [file, Object.fromEntries(Object.entries(t).map(([k, v]) => [k, Math.round(v)]))]);
	process.stdout.write(`${JSON.stringify(Object.fromEntries(rounded), null, '\t')}\n`);
} else {
	const times = JSON.parse(fs.readFileSync(`${here}/times.json`, 'utf8')) as Times;
	const viewerOnly = process.env.E2E_FIREFOX === 'viewer';
	const seconds = (file: string): number => {
		const t = times[file];
		if (!t) return 20;
		return (t.chromium ?? 0) + (viewerOnly && !file.startsWith('viewer-') ? 0 : (t.firefox ?? 0));
	};
	const shards = Array.from({ length: Number(rest[0]) }, () => ({ seconds: 0, files: [] as string[] }));
	const mine = shards[Number(shard) - 1];
	if (!mine) throw new Error('usage: node e2e/shards.ts <shard, from 1> <shards>');
	const specs = fs.readdirSync(here).filter((f) => f.endsWith('.spec.ts'));
	for (const file of specs.sort((a, b) => seconds(b) - seconds(a) || (a < b ? -1 : 1))) {
		const least = shards.reduce((a, b) => (b.seconds < a.seconds ? b : a));
		least.seconds += seconds(file);
		least.files.push(`e2e/${file}`);
	}
	console.error(`shard ${shard}: ${mine.files.length} files, ${Math.round(mine.seconds)} seconds of tests`);
	process.stdout.write(`${mine.files.join(' ')}\n`);
}
