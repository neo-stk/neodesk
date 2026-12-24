// @vitest-environment node
import * as v from 'valibot';
import { describe, expect, test } from 'vitest';
import { BookList, type BookMember } from '../../src/lib/api/address-books.ts';
import { ruleKey, ruleOptions, sortMembers } from '../../src/lib/devices/address-books.ts';

describe('address books', () => {
	test('rules have the labels the apps use, and 0 is an account that manages every book', () => {
		expect([1, 2, 3, 0].map(ruleKey)).toEqual([
			'address_books.rule_read',
			'address_books.rule_read_write',
			'address_books.rule_full_control',
			'address_books.rule_manages_all'
		]);
		expect(ruleOptions((k) => k.split('.')[1] ?? k)).toEqual([
			{ value: '1', label: 'rule_read' },
			{ value: '2', label: 'rule_read_write' },
			{ value: '3', label: 'rule_full_control' }
		]);
	});

	test('members are sorted by name without regard to case', () => {
		const m = (username: string): BookMember => ({ id: username.length, username, rule: 1 });
		expect(sortMembers([m('zed'), m('Anna'), m('bob')]).map((x) => x.username)).toEqual([
			'Anna',
			'bob',
			'zed'
		]);
	});

	test('a book whose owner was deleted reads with owner null and no members', () => {
		const list = v.parse(BookList, {
			books: [{ guid: 'g', name: 'Desk', owner: null, members: null, entries: '4', rule: 0, manage: true }],
			can_create: true
		});
		expect(list.books[0]).toMatchObject({
			guid: 'g',
			owner: null,
			members: [],
			entries: 4,
			manage: true,
			remove: false
		});
		expect(list.manage_all).toBe(false);
	});
});
