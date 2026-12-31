/**
 * Puts routes.json next to the build's index.html: every page of the app with
 * the pattern SvelteKit matches its path against (groups left out, [param],
 * [[optional]] and [...rest] as SvelteKit reads them). The server
 * (neodesk-server/console/webui/page.go) answers an address that matches none of them
 * with status 404, and the app shows its not-found page there.
 *
 * Next to it, redirects.json: the old addresses of the console and where
 * they lead now (src/lib/redirects.ts), which the server follows for an
 * address it is asked for first.
 */
import fs from 'node:fs';
import path from 'node:path';
import type { Adapter, Builder } from '@sveltejs/kit';
import { REDIRECTS } from '../src/lib/redirects.ts';

export interface RouteEntry {
	/** The route's folder under src/routes, e.g. "/(console)/policies/[[orgId]]" */
	id: string;
	/** RegExp source matched against the decoded path without the base */
	pattern: string;
}

export function routeEntries(routes: Builder['routes']): RouteEntry[] {
	return routes.map((r) => ({ id: r.id, pattern: r.pattern.source }));
}

/** The adapter, then routes.json and redirects.json in its output folder (the adapter empties it first) */
export function withRoutesList(adapter: Adapter, dir: string): Adapter {
	return {
		...adapter,
		async adapt(builder) {
			await adapter.adapt(builder);
			const list = routeEntries(builder.routes);
			fs.writeFileSync(path.join(dir, 'routes.json'), JSON.stringify(list, null, '\t') + '\n');
			builder.log.minor(`Wrote routes.json (${list.length} pages)`);
			fs.writeFileSync(path.join(dir, 'redirects.json'), JSON.stringify(REDIRECTS, null, '\t') + '\n');
			builder.log.minor(`Wrote redirects.json (${REDIRECTS.length} old addresses)`);
		}
	};
}
