/**
 * The demo's chat: the conversations recorded from the seeded instance
 * (scripts/demo/crawl.ts), kept with the visitor's other changes. It
 * answers the page's requests under /api/chat that depend on them and is
 * the other end of the chat's socket. Nobody writes back.
 */

import type {
	Conversation,
	Device,
	InboxItem,
	LastMessage,
	Message,
	Party,
	Person,
	ReadMark,
	Summary,
	TeamItem
} from '#lib/chat/types.ts';
import type { Answer, DemoStore } from './store.ts';

/** Where the recording keeps the chat: no address of the server */
export const CHAT_KEY = '/api/chat/recorded';
export const CHAT_SOCKET = '/ws/chat-operator/panel';

type Obj = Record<string, unknown>;
type Me = { id: number; name: string; username: string };

export interface Room {
	conversation: Conversation;
	device?: Device;
	people?: Person[];
	/** Who a support conversation can be handed to */
	assignable?: Person[];
	messages: Message[];
	reads: ReadMark[];
}

/** What the crawl records: the socket's greeting and every conversation */
export interface ChatRecording {
	welcome: Obj & { me: Me };
	rooms: Room[];
}

const isObj = (v: unknown): v is Obj => !!v && typeof v === 'object' && !Array.isArray(v);
const json = (status: number, body: Obj): Answer => ({ status, type: 'application/json', body });
const ok = (body: Obj): Answer => json(200, { success: true, ...body });
const has = (text: string | undefined, q: string) => (text ?? '').toLowerCase().includes(q);

export class DemoChat {
	private store: DemoStore;
	private pages = new Set<(frame: Obj) => void>();

	// Written out: crawl.ts imports this file, and Node strips types only
	constructor(store: DemoStore) {
		this.store = store;
	}

	/** A page opens the chat's socket; the function returned closes it */
	join(page: (frame: Obj) => void): () => void {
		this.pages.add(page);
		if (this.store.get(CHAT_KEY)) page(this.state().welcome);
		return () => this.pages.delete(page);
	}

	/* ── The conversations ── */

	private state(): ChatRecording {
		return structuredClone(this.store.get(CHAT_KEY)?.body) as ChatRecording;
	}

	private save(state: ChatRecording): void {
		this.store.set(CHAT_KEY, json(200, state as unknown as Obj));
	}

	/** A conversation; one with a computer nobody wrote to yet is made here */
	private room(state: ChatRecording, id: string): Room | null {
		const room = state.rooms.find((r) => r.conversation.id === id);
		if (room) return room;
		const { devices } = (this.store.get('/api/chat/devices')?.body ?? {}) as { devices?: Device[] };
		const device = devices?.find((d) => d.id === id);
		return device ? this.addRoom(state, { id, kind: 'support' }, { device }) : null;
	}

	private addRoom(
		state: ChatRecording,
		conversation: Pick<Conversation, 'id' | 'kind' | 'title'>,
		rest: Partial<Room>
	): Room {
		const room: Room = {
			conversation: { ...conversation, state: 'open', last_message_id: '0', last_message_at: null },
			assignable: state.rooms.find((r) => r.assignable)?.assignable,
			messages: [],
			reads: [],
			...rest
		};
		state.rooms.push(room);
		return room;
	}

	private tell(frame: Obj): void {
		for (const page of this.pages) page(structuredClone(frame));
	}

	/** Saves a change to a conversation and tells the page */
	private changed(state: ChatRecording, room: Room): void {
		this.save(state);
		this.tell({ type: 'conversation.updated', conversation: room.conversation });
	}

	/* ── Requests ── */

	handle(method: string, path: string, search: string, body: unknown): Answer | null {
		if (!path.startsWith('/api/chat/') || !this.store.get(CHAT_KEY)) return null;
		const state = this.state();
		const params = new URLSearchParams(search);
		const input = isObj(body) ? body : {};
		if (method === 'GET') {
			if (path === '/api/chat/inbox') return this.inbox(state, params);
			if (path === '/api/chat/team') return this.team(state);
			if (path === '/api/chat/summary') return ok({ ...this.summary(state) });
			if (path === '/api/chat/search') return this.search(state, params);
		}
		if (method === 'POST' && path === '/api/chat/team/direct') {
			const who = this.colleagues([input.account_id]);
			const id = `dm:${[state.welcome.me.id, ...who.map((p) => p.id)].sort((a, b) => a - b).join(':')}`;
			const room = this.room(state, id) ?? this.addRoom(state, { id, kind: 'dm' }, { people: who });
			this.save(state);
			return ok({ conversation: room.conversation });
		}
		if (method === 'POST' && path === '/api/chat/team/groups') {
			const people = this.colleagues(Array.isArray(input.members) ? input.members : []);
			const group = { id: `group:${this.store.newId()}`, kind: 'group' as const, title: String(input.title) };
			const room = this.addRoom(state, group, { people });
			this.changed(state, room);
			return ok({ conversation: room.conversation });
		}
		// Files stay out of the browser's small store; teams are set up on a server
		if (path === '/api/chat/upload' || (method !== 'GET' && path.startsWith('/api/chat/team/teams')))
			return json(404, { success: false, error: 'Not available in the demo' });
		const one = /^\/api\/chat\/(?:conversations|team\/groups)\/([^/]+)(?:\/(\w+))?$/.exec(path);
		if (!one) return null;
		const room = this.room(state, decodeURIComponent(one[1] ?? ''));
		if (!room) return json(404, { success: false, error: 'Not available in the demo' });
		if (method === 'GET') {
			const { conversation, device, people, assignable } = room;
			return ok({ conversation, device, people, assignable });
		}
		this.change(state, room, one[2] ?? '', input);
		return ok({ conversation: room.conversation, help_requests_resolved: 0 });
	}

	private change(state: ChatRecording, room: Room, verb: string, input: Obj): void {
		const c = room.conversation;
		if (verb === 'assign') {
			const to = room.assignable?.find((p) => p.id === Number(input.account_id));
			c.assignee_id = to?.id ?? 0;
			c.assignee_name = to?.name ?? '';
		} else if (verb === 'close') {
			c.state = 'closed';
			c.closed_at = new Date().toISOString();
			c.closed_by = state.welcome.me.name;
			c.close_note = String(input.note ?? '');
			delete c.waiting_since;
		} else if (verb === 'reopen') {
			c.state = 'open';
		} else if (verb === 'link') {
			for (const key of ['ticket_id', 'help_request_id'] as const)
				if (key in input) c[key] = Number(input[key]);
		} else if (!verb) {
			c.title = String(input.title ?? c.title);
			if (Array.isArray(input.members)) room.people = this.colleagues(input.members);
		}
		this.changed(state, room);
	}

	private colleagues(ids: unknown[]): Person[] {
		const { people } = (this.store.get('/api/chat/team')?.body ?? {}) as { people?: Person[] };
		return (people ?? []).filter((p) => ids.map(Number).includes(p.id));
	}

	private inbox(state: ChatRecording, params: URLSearchParams): Answer {
		const me = state.welcome.me.id;
		const q = (params.get('q') ?? '').trim().toLowerCase();
		const all = state.rooms.filter(
			({ device: d }) => d && (!q || [d.name, d.id, d.hostname, d.owner, d.folder].some((x) => has(x, q)))
		);
		const open = all.filter((r) => r.conversation.state === 'open');
		const mine = open.filter((r) => r.conversation.assignee_id === me);
		const closed = all.filter((r) => r.conversation.state === 'closed');
		const nobodys = open.filter((r) => !r.conversation.assignee_id);
		const filter = params.get('filter');
		const shown = newestFirst(filter === 'mine' ? mine : filter === 'closed' ? closed : open);
		// Those nobody has first
		if (shown.length === open.length)
			shown.sort((a, b) => Number(nobodys.includes(b)) - Number(nobodys.includes(a)));
		return ok({
			conversations: shown.map(
				(r) => ({ ...r.conversation, device: r.device, ...this.newest(state, r) }) as InboxItem
			),
			counts: {
				open: open.length,
				mine: mine.length,
				closed: closed.length,
				unassigned: nobodys.length
			}
		});
	}

	private team(state: ChatRecording): Answer {
		const recorded = (this.store.get('/api/chat/team')?.body ?? {}) as Obj;
		const rooms = state.rooms.filter((r) => ['dm', 'group', 'team'].includes(r.conversation.kind));
		return ok({
			...recorded,
			conversations: newestFirst(rooms).map(
				(r) => ({ ...r.conversation, people: r.people ?? [], ...this.newest(state, r) }) as TeamItem
			)
		});
	}

	private newest(state: ChatRecording, room: Room): { last_message: LastMessage | null; unread: number } {
		const m = room.messages.at(-1);
		const last_message = m
			? {
					text: m.text,
					from_kind: m.from.kind,
					from_name: m.from.name,
					at: m.created_at,
					deleted: m.deleted,
					files: m.attachments.length,
					...(m.event ? { event: JSON.stringify(m.event) } : {})
				}
			: null;
		return { last_message, unread: this.unread(state, room) };
	}

	private unread({ welcome: { me } }: ChatRecording, room: Room): number {
		const mark = room.reads.find((r) => r.reader.kind === 'user' && r.reader.id === String(me.id));
		return room.messages.filter(
			(m) => Number(m.id) > Number(mark?.up_to ?? 0) && m.from.kind !== 'system' && !isFrom(m, me)
		).length;
	}

	private summary(state: ChatRecording): Summary {
		const me = state.welcome.me.id;
		const count = (rooms: Room[]) =>
			Object.fromEntries(
				rooms.map((r) => [r.conversation.id, this.unread(state, r)] as const).filter(([, n]) => n > 0)
			);
		const support = state.rooms.filter(
			({ conversation: c, device }) =>
				device && c.state === 'open' && (!c.assignee_id || c.assignee_id === me)
		);
		const unread = count(support);
		const team = count(state.rooms.filter((r) => !r.device));
		return {
			support: {
				unread,
				unread_conversations: Object.keys(unread).length,
				waiting: support.filter((r) => r.conversation.waiting_since).length
			},
			team: { by_conversation: team, unread: Object.values(team).reduce((a, b) => a + b, 0) }
		};
	}

	private search(state: ChatRecording, params: URLSearchParams): Answer {
		const q = (params.get('q') ?? '').trim().toLowerCase();
		const only = params.get('conversation_id');
		const rooms = state.rooms.filter((r) =>
			only ? r.conversation.id === only : !!r.device === (params.get('section') !== 'team')
		);
		const messages = rooms
			.flatMap((r) => r.messages)
			.filter((m) => !m.deleted && has(m.text, q))
			.sort((a, b) => Number(b.id) - Number(a.id));
		const conversations = Object.fromEntries(
			rooms.map(({ conversation: { id, kind, title }, device, people }) => [
				id,
				{ id, kind, name: title || device?.name || people?.[0]?.name || '' }
			])
		);
		return ok({ messages, conversations });
	}

	/* ── Frames from the page (console/routes/chat/PROTOCOL.md) ── */

	receive(frame: Obj): void {
		if (!this.store.get(CHAT_KEY)) return;
		const state = this.state();
		const { me } = state.welcome;
		const id = String(frame.conversation_id ?? '');
		if (frame.type === 'presence') this.tell({ type: 'presence', user_id: me.id, status: frame.status });
		if (['edit', 'delete', 'react'].includes(String(frame.type))) return this.touch(state, frame);
		const room = id ? this.room(state, id) : null;
		if (!room) return;
		if (frame.type === 'history') {
			const { messages, reads } = room;
			// Every message at once: there are no older ones
			const older = String(frame.before ?? '0') !== '0';
			this.tell({
				type: 'history',
				conversation_id: id,
				before: frame.before,
				more: false,
				messages: older ? [] : messages,
				reads
			});
		} else if (frame.type === 'send') {
			const last = Math.max(0, ...state.rooms.flatMap((r) => r.messages.map((m) => Number(m.id))));
			const quoted = room.messages.find((m) => m.id === frame.reply_to);
			const message: Message = {
				id: String(last + 1),
				conversation_id: id,
				from: party(me),
				text: String(frame.text ?? ''),
				reply_to: quoted
					? { id: quoted.id, from_name: quoted.from.name, preview: quoted.text.slice(0, 120) }
					: null,
				attachments: [],
				created_at: new Date().toISOString(),
				edited_at: null,
				deleted: false,
				reactions: {},
				client_id: String(frame.client_id ?? '')
			};
			room.messages.push(message);
			Object.assign(room.conversation, {
				state: 'open',
				last_message_id: message.id,
				last_message_at: message.created_at
			});
			delete room.conversation.waiting_since;
			this.save(state);
			this.tell({ type: 'message.new', message });
		} else if (frame.type === 'read') {
			const reader = { kind: 'user' as const, id: String(me.id) };
			const up_to = String(frame.up_to ?? room.conversation.last_message_id);
			room.reads = [...room.reads.filter((r) => r.reader.id !== reader.id), { reader, up_to }];
			this.save(state);
			this.tell({ type: 'read', conversation_id: id, reader, up_to });
		}
	}

	/** An edit, a deletion or a reaction */
	private touch(state: ChatRecording, frame: Obj): void {
		const message = state.rooms.flatMap((r) => r.messages).find((m) => m.id === frame.message_id);
		if (!message) return;
		const me = party(state.welcome.me);
		if (frame.type === 'edit') {
			message.text = String(frame.text ?? '');
			message.edited_at = new Date().toISOString();
		} else if (frame.type === 'delete') {
			Object.assign(message, { text: '', deleted: true, attachments: [], reactions: {} });
		} else {
			const emoji = String(frame.emoji);
			const others = (message.reactions[emoji] ?? []).filter((p) => p.id !== me.id || p.kind !== me.kind);
			const now = { ...message.reactions, [emoji]: frame.on ? [...others, me] : others };
			message.reactions = Object.fromEntries(Object.entries(now).filter(([, who]) => who.length));
		}
		this.save(state);
		this.tell({ type: 'message.updated', message });
	}
}

const party = (me: Me): Party => ({ kind: 'user', id: String(me.id), name: me.name });
const isFrom = (m: Message, me: Me) => m.from.kind === 'user' && m.from.id === String(me.id);
const newestFirst = (rooms: Room[]) =>
	[...rooms].sort((a, b) =>
		(b.conversation.last_message_at ?? '').localeCompare(a.conversation.last_message_at ?? '')
	);
