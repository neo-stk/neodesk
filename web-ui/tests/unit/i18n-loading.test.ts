// @vitest-environment node
/**
 * "Loading the console" is announced before the console's strings load, so
 * the console carries it in every language itself (#635): the table holds
 * every language file's text, and the start picks the saved language, else
 * the browser's.
 */
import fs from 'node:fs';
import path from 'node:path';
import { describe, expect, test } from 'vitest';
import { LOADING_CONSOLE, loadingConsoleText } from '../../src/lib/i18n/loading.ts';

const langDir = path.resolve(__dirname, '../../../neodesk-server/console/static/files/lang');

describe('Loading the console before the strings load', () => {
	test('the table has every language file and its text', () => {
		const files = fs.readdirSync(langDir).filter((f) => f.endsWith('.json'));
		const want: Record<string, string> = {};
		for (const f of files)
			want[f.slice(0, -5)] = JSON.parse(fs.readFileSync(path.join(langDir, f), 'utf8')).shell.loading_console;
		expect(LOADING_CONSOLE).toEqual(want);
	});

	test('the saved language wins, then the browser languages, then English', () => {
		expect(loadingConsoleText('de', ['fr-FR'])).toBe('Die Konsole wird geladen');
		expect(loadingConsoleText(null, ['de-AT', 'en'])).toBe('Die Konsole wird geladen');
		expect(loadingConsoleText(null, ['xx', 'pt-BR'])).toBe('A carregar a consola');
		expect(loadingConsoleText(null, ['zh-Hant-TW'])).toBe('正在載入主控台');
		expect(loadingConsoleText(null, ['zh-CN'])).toBe('正在加载控制台');
		expect(loadingConsoleText(null, ['xx'])).toBe('Loading the console');
		expect(loadingConsoleText('', [])).toBe('Loading the console');
	});
});
