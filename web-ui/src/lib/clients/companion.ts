/**
 * The NeoDesk Companion tab (/devices/add?tab=companion) without a DOM:
 * turning the server's error codes into sentences, the old strings' {{name}}
 * placeholders, and who may open the page. Tested in
 * tests/unit/clients/pages.test.ts.
 */

/** Fill the agents strings' {{name}} placeholders (the console's own use {name}) */
export function fill(text: string, values: Record<string, string>): string {
	return text.replace(/\{\{(\w+)\}\}/g, (m, k: string) => values[k] ?? m);
}

/**
 * The import answers "code" or "code:detail" (generic_agent_release_*):
 * the sentence for the code, with the detail in {{detail}} or after it in
 * brackets. Unknown codes and plain messages get the fallback.
 */
export function releaseError(
	raw: string | null | undefined,
	lookup: (key: string) => string | undefined,
	fallback: string
): string {
	const text = String(raw ?? '').trim();
	if (!text) return fallback;
	const colon = text.indexOf(':');
	const code = colon === -1 ? text : text.slice(0, colon);
	const detail = colon === -1 ? '' : text.slice(colon + 1);
	let msg = /^[a-z0-9_]+$/.test(code) ? lookup(`generator.errors.${code}`) : undefined;
	if (!msg) return fallback;
	if (detail) {
		if (msg.includes('{{detail}}')) msg = msg.split('{{detail}}').join(detail);
		else if (!msg.includes(detail)) msg = `${msg} (${detail})`;
	}
	return msg;
}

/** The state an import leaves (GET /api/companion-releases/auto-import) */
export interface ImportState {
	importing?: boolean | null;
	last_result?: string | null;
	last_import?: string | null;
	last_error?: string | null;
}

/**
 * What an import came to, from the state it left: null while it runs,
 * else the message for the page and its tone. imported is the sentence
 * with {{tag}}; lookup and fallback translate the server's codes as
 * releaseError does.
 */
export function importResult(
	state: ImportState,
	imported: string,
	lookup: (key: string) => string | undefined,
	fallback: string
): { message: string; tone: 'ok' | 'error' } | null {
	if (state.importing) return null;
	switch (state.last_result) {
		case 'imported':
			return { message: fill(imported, { tag: state.last_import ?? '' }), tone: 'ok' };
		case 'up_to_date':
			// Another server stored the release meanwhile
			return {
				message: releaseError(
					`generic_agent_release_already_imported:${state.last_import ?? ''}`,
					lookup,
					fallback
				),
				tone: 'ok'
			};
		case 'failed':
			return { message: releaseError(state.last_error, lookup, fallback), tone: 'error' };
	}
	return { message: fallback, tone: 'error' };
}
