// @vitest-environment node
import { describe, expect, test } from 'vitest';
import { fileEventDetails } from '../../../src/lib/rules/dataguard.ts';

describe('fileEventDetails', () => {
	test('reads a transfer with direction, count and names', () => {
		expect(
			fileEventDetails({ details: { direction: 'outgoing', count: 2, files: ['a.exe', 'b.doc'] } })
		).toEqual({ direction: 'outgoing', count: 2, files: ['a.exe', 'b.doc'] });
	});

	test('parses details given as JSON text', () => {
		expect(fileEventDetails({ details: '{"direction":"incoming","count":1,"files":["x"]}' })).toEqual({
			direction: 'incoming',
			count: 1,
			files: ['x']
		});
	});

	test('no file names when the policy did not opt in', () => {
		expect(fileEventDetails({ details: { direction: 'incoming', count: 3 } })).toEqual({
			direction: 'incoming',
			count: 3,
			files: []
		});
	});

	test('a rename may carry neither direction nor count', () => {
		expect(fileEventDetails({ details: { files: ['old.txt'] } })).toEqual({ files: ['old.txt'] });
	});

	test('bad shapes and broken JSON give an empty result', () => {
		expect(fileEventDetails({ details: null })).toEqual({ files: [] });
		expect(fileEventDetails({ details: 'not json' })).toEqual({ files: [] });
		expect(fileEventDetails({ details: { direction: 'sideways', count: 'two', files: [1, 'ok'] } })).toEqual({
			files: ['ok']
		});
	});
});
