/**
 * Shared address books (console/routes/addressbooks): the books the apps
 * show next to each account's own book, with their members and each
 * member's rule. Reading needs device.view, making a book device.edit;
 * renaming and changing members need full control of the book, deleting
 * its ownership (the server-level roles may do all of it for every book).
 * Answers are `{ success, data }`.
 */

import * as v from 'valibot';
import { api, Ok, wrapped } from './client.ts';
import { Bool, List, Str } from './lists.ts';

const Num = v.optional(
	v.pipe(
		v.nullable(v.union([v.number(), v.string()])),
		v.transform((n) => {
			const x = Number(n ?? 0);
			return Number.isFinite(x) ? x : 0;
		})
	),
	0
);

/** The rules a member may have, as the apps number them */
export const RULES = [1, 2, 3] as const;
export type Rule = (typeof RULES)[number];

export const BookAccount = v.looseObject({ id: Num, username: Str });
export type BookAccount = v.InferOutput<typeof BookAccount>;

export const BookMember = v.looseObject({ id: Num, username: Str, rule: Num });
export type BookMember = v.InferOutput<typeof BookMember>;

export const SharedBook = v.looseObject({
	guid: Str,
	name: Str,
	note: Str,
	/** null once the owner's account was deleted */
	owner: v.optional(v.nullable(BookAccount), null),
	entries: Num,
	members: List(BookMember),
	/** The account's own rule: 3 owner, 0 none (it manages every book) */
	rule: Num,
	/** Devices may add themselves with RustDesk's preset address book options */
	self_join: Bool,
	manage: Bool,
	remove: Bool,
	created_at: Str,
	updated_at: Str
});
export type SharedBook = v.InferOutput<typeof SharedBook>;

export const BookList = v.looseObject({
	books: List(SharedBook),
	can_create: Bool,
	manage_all: Bool
});
export type BookList = v.InferOutput<typeof BookList>;

const enc = encodeURIComponent;

export function listBooks(signal?: AbortSignal): Promise<BookList> {
	return api(wrapped(BookList), '/api/address-books', { signal });
}

/** The accounts the signed-in account may add as members */
export async function listBookAccounts(signal?: AbortSignal): Promise<BookAccount[]> {
	return api(wrapped(List(BookAccount)), '/api/address-books/accounts', { signal });
}

export interface BookInput {
	name?: string;
	note?: string;
	self_join?: boolean;
}

export function createBook(body: BookInput): Promise<SharedBook> {
	return api(wrapped(SharedBook), '/api/address-books', { method: 'POST', body });
}

export function updateBook(guid: string, body: BookInput): Promise<SharedBook> {
	return api(wrapped(SharedBook), `/api/address-books/${enc(guid)}`, { method: 'PATCH', body });
}

export function deleteBook(guid: string) {
	return api(Ok, `/api/address-books/${enc(guid)}`, { method: 'DELETE' });
}

/** Replaces the book's members; owner hands the book to another account (server-level roles only) */
export function saveMembers(
	guid: string,
	members: { id: number; rule: number }[],
	owner?: number
): Promise<SharedBook> {
	return api(wrapped(SharedBook), `/api/address-books/${enc(guid)}/members`, {
		method: 'PUT',
		body: owner === undefined ? { members } : { members, owner }
	});
}
