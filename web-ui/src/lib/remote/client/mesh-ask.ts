/**
 * The question to the person at a MeshAgent computer before a session (the
 * mesh group's setting). The server says in its answer whether the computer
 * asks (asks_person); the agent then says over the relay what came of it, and
 * nothing of the computer comes before "allowed".
 */
import { ApiError } from '#lib/api/client.ts';
import { t } from '#lib/i18n/i18n.svelte.ts';
import { fieldOf } from './fields.ts';

const STATES = ['waiting', 'allowed', 'refused', 'timeout', 'nobody', 'failed'] as const;
export type AskState = (typeof STATES)[number];
/** cannot: the server opened no session, because the agent can't ask */
export type AskEnd = Exclude<AskState, 'waiting' | 'allowed'> | 'cannot';

/** What a message of the relay says about the question, null for any other message */
export function askState(data: unknown): AskState | null {
	if (typeof data !== 'string' || !data.startsWith('{')) return null;
	try {
		const msg: unknown = JSON.parse(data);
		if (fieldOf(msg, 'ctrlChannel') !== '102938' || fieldOf(msg, 'type') !== 'ask') return null;
		return STATES.find((s) => s === fieldOf(msg, 'state')) ?? null;
	} catch {
		return null;
	}
}

export function askText(state: 'waiting' | AskEnd): string {
	return t(`mesh.ask_${state}`);
}

/** The server's refusal of a session that needs a question the agent can't ask */
export function cannotAsk(answer: unknown): boolean {
	return fieldOf(answer, 'code') === 'agent_cannot_ask';
}

export function asksPerson(answer: unknown): boolean {
	return fieldOf(answer, 'asks_person') === true;
}

/** For a request that opens a session: that refusal in words, any other error as it is */
export function saysCannotAsk(err: unknown): never {
	if (err instanceof ApiError && err.code === 'agent_cannot_ask') throw new Error(askText('cannot'));
	throw err;
}
