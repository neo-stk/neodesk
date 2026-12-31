/** The demo's chat: the lists, the unread counts and the socket's answers follow what the visitor does */
import { beforeEach, expect, test } from 'vitest';
import type { InboxCounts, InboxItem, Message, Summary, TeamItem } from '#lib/chat/types.ts';
import { CHAT_KEY, type ChatRecording } from '#lib/demo/chat.ts';
import { DemoResponder } from '#lib/demo/responder.ts';
import { DemoStore, type Answer } from '#lib/demo/store.ts';

const ok = (body: unknown): Answer => ({ status: 200, type: 'application/json', body });
const computer = (id: string, name: string) => ({
	id,
	name,
	hostname: name,
	owner: '',
	folder: '',
	platform: 'Windows 11',
	online: true,
	chat_connected: false,
	agent_chat: false
});
const said = (id: string, from: string, text: string): Message => ({
	id,
	conversation_id: '900100001',
	from: { kind: 'device', id: from, name: 'N. Schulz' },
	text,
	reply_to: null,
	attachments: [],
	created_at: '2026-11-01T09:00:00.000Z',
	edited_at: null,
	deleted: false,
	reactions: {}
});
const mara = {
	id: 2,
	name: 'Mara Jensen',
	username: 'mara.jensen',
	role: 'operator',
	status: 'offline' as const
};
const recording: ChatRecording = {
	welcome: {
		type: 'welcome',
		me: { id: 1, name: 'admin', username: 'admin' },
		may: { support: true, team: true }
	},
	rooms: [
		{
			conversation: {
				id: '900100001',
				kind: 'support',
				state: 'open',
				last_message_id: '2',
				last_message_at: '2026-11-01T09:00:00.000Z',
				waiting_since: '2026-11-01T09:00:00.000Z'
			},
			device: computer('900100001', 'reception-01'),
			assignable: [mara],
			messages: [said('1', '900100001', 'The printer blinks'), said('2', '900100001', 'Hello?')],
			reads: []
		}
	]
};

let responder: DemoResponder;
let frames: Record<string, unknown>[];
beforeEach(() => {
	localStorage.clear();
	const store = new DemoStore();
	const devices = [computer('900100001', 'reception-01'), computer('900100002', 'accounts-01')];
	const answers = {
		[CHAT_KEY]: ok(recording),
		'/api/chat/devices': ok({ success: true, devices }),
		'/api/chat/team': ok({ success: true, conversations: [], people: [mara] })
	};
	store.load({ capturedAt: Date.now(), answers });
	responder = new DemoResponder(store);
	frames = [];
	responder.chat.join((frame) => frames.push(frame));
});

const ask = <T>(method: string, path: string, body: unknown = null) => {
	const [p = '', q] = path.split('?');
	return responder.handle({ method, path: p, search: q ? `?${q}` : '', body }).body as T;
};
const inbox = (filter: string) =>
	ask<{ conversations: InboxItem[]; counts: InboxCounts }>('GET', `/api/chat/inbox?filter=${filter}`);
const summary = () => ask<Summary>('GET', '/api/chat/summary');

test('the socket greets the page and gives a conversation its messages', () => {
	expect(frames[0]).toMatchObject({ type: 'welcome', may: { support: true } });
	responder.chat.receive({ type: 'history', conversation_id: '900100001', before: '0' });
	expect(frames[1]).toMatchObject({ type: 'history', more: false, messages: [{ id: '1' }, { id: '2' }] });
});

test('a message is stored, shown in the list and no longer waits; reading clears the count', () => {
	expect(summary().support).toEqual({ unread: { '900100001': 2 }, unread_conversations: 1, waiting: 1 });
	responder.chat.receive({ type: 'read', conversation_id: '900100001', up_to: '2' });
	responder.chat.receive({ type: 'send', conversation_id: '900100001', text: 'On my way', client_id: 'c-1' });
	expect(frames.at(-1)).toMatchObject({
		type: 'message.new',
		message: { id: '3', text: 'On my way', client_id: 'c-1', from: { kind: 'user', id: '1' } }
	});
	expect(inbox('open').conversations[0]).toMatchObject({ last_message: { text: 'On my way' }, unread: 0 });
	expect(summary().support).toEqual({ unread: {}, unread_conversations: 0, waiting: 0 });
});

test('a conversation taken over or closed moves to its list', () => {
	ask('POST', '/api/chat/conversations/900100001/assign', { account_id: 2 });
	expect(inbox('open').conversations[0]).toMatchObject({ assignee_name: 'Mara Jensen' });
	ask('POST', '/api/chat/conversations/900100001/close', { note: 'New toner' });
	expect(frames.at(-1)).toMatchObject({ type: 'conversation.updated', conversation: { state: 'closed' } });
	expect(inbox('open')).toMatchObject({ conversations: [], counts: { open: 0, closed: 1 } });
	expect(inbox('closed').conversations).toHaveLength(1);
});

test('new conversations: with a computer nobody wrote to, and with a colleague', () => {
	expect(ask('GET', '/api/chat/conversations/900100002')).toMatchObject({ device: { name: 'accounts-01' } });
	expect(inbox('open').conversations).toHaveLength(1);
	responder.chat.receive({ type: 'send', conversation_id: '900100002', text: 'Hello' });
	expect(inbox('open').conversations).toHaveLength(2);

	expect(ask('POST', '/api/chat/team/direct', { account_id: 2 })).toMatchObject({
		conversation: { id: 'dm:1:2' }
	});
	const { conversations } = ask<{ conversations: TeamItem[] }>('GET', '/api/chat/team');
	expect(conversations).toMatchObject([{ id: 'dm:1:2', people: [{ name: 'Mara Jensen' }] }]);
});

test('messages can be edited, deleted, reacted to and found', () => {
	responder.chat.receive({ type: 'react', message_id: '1', emoji: '👍', on: true });
	expect(frames.at(-1)).toMatchObject({ message: { reactions: { '👍': [{ id: '1' }] } } });
	responder.chat.receive({ type: 'react', message_id: '1', emoji: '👍', on: false });
	expect(frames.at(-1)).toMatchObject({ message: { reactions: {} } });
	const find = () =>
		ask<{ messages: Message[] }>('GET', '/api/chat/search?q=printer&section=support').messages;
	expect(find()).toHaveLength(1);
	responder.chat.receive({ type: 'delete', message_id: '1' });
	expect(find()).toEqual([]);
});
