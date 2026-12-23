import { chromium, type FullConfig } from '@playwright/test';
import fs from 'node:fs';
import { keepHeadersPrivate } from './private-requests.ts';
import { authFile, type Role } from './roles.ts';

/**
 * A failed test leaves a trace with every request, so also with the session
 * cookies and CSRF tokens of the e2e accounts. When the run left one, their
 * sessions end here: a trace someone shares opens nothing. The next run
 * signs in again; after a run without a failure the sessions are kept.
 */
export default async function globalTeardown(config: FullConfig): Promise<void> {
	const dirs = new Set(config.projects.map((p) => p.outputDir));
	const traced = [...dirs].some(
		(dir) =>
			fs.existsSync(dir) &&
			fs.readdirSync(dir, { recursive: true }).some((f) => String(f).endsWith('trace.zip'))
	);
	if (!traced || !fs.existsSync('e2e/.auth/available.json')) return;
	const roles = JSON.parse(fs.readFileSync('e2e/.auth/available.json', 'utf8')) as Role[];
	const baseURL = config.projects[0]?.use.baseURL ?? 'http://host.docker.internal:5000';
	const browser = await chromium.launch();
	for (const role of roles) {
		const context = await browser.newContext({ baseURL, storageState: authFile(role) });
		keepHeadersPrivate(context.request);
		const boot = await context.request.get('/api/console/bootstrap', {
			headers: { Accept: 'application/json' }
		});
		// A session a test ended already has nothing to sign out
		if (boot.ok()) {
			const { csrf_token: csrf } = (await boot.json()) as { csrf_token: string };
			const out = await context.request.post('/api/auth/logout', {
				headers: { 'X-CSRF-Token': csrf },
				data: {}
			});
			if (!out.ok())
				throw new Error(
					`the trace of a failed test holds the session of ${role}, and signing it out answered ${out.status()}`
				);
		}
		await context.close();
		fs.rmSync(authFile(role), { force: true });
	}
	await browser.close();
}
