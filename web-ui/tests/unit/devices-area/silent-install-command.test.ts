// @vitest-environment node
/**
 * The silent install of NeoDesk Companion: the properties and the command
 * the Silent install tab shows, the same as install.cmd in the download.
 */
import { describe, expect, test } from 'vitest';
import {
	installCommand,
	msiValue,
	powershellCommand,
	properties,
	tokenForFolder,
	tokenLooksRight
} from '../../../src/lib/devices-area/add/silent-install-command.ts';

const values = {
	idServer: 'support.example.com:21116',
	key: 'abc+/=',
	api: 'https://support.example.com',
	token: '0123456789abcdef0123456789abcdef',
	group: 0
};

describe('the silent install of NeoDesk Companion', () => {
	test('names SERVER, KEY, API and TOKEN in that order, GROUP only with a folder', () => {
		expect(installCommand(values)).toBe(
			'msiexec /i neodesk-companion.msi /qn SERVER=support.example.com:21116 KEY=abc+/= API=https://support.example.com TOKEN=0123456789abcdef0123456789abcdef'
		);
		expect(installCommand({ ...values, group: 12 })).toMatch(
			/ TOKEN=0123456789abcdef0123456789abcdef GROUP=12$/
		);
		expect(properties({ ...values, api: '' }).map((p) => p.name)).toEqual(['SERVER', 'KEY', 'TOKEN']);
	});

	test('quotes what msiexec would split, as install.cmd does', () => {
		expect(msiValue('plain')).toBe('plain');
		expect(msiValue('a b')).toBe('"a b"');
		expect(msiValue('say "hi"')).toBe('"say ""hi"""');
		expect(msiValue('')).toBe('""');
		expect(installCommand({ ...values, api: 'https://x/a b' })).toContain(' API="https://x/a b" ');
	});

	test('the PowerShell line quotes the path of the download, which can hold a space', () => {
		expect(powershellCommand("https://x/o'hara.msi", { ...values, api: '', key: 'a b' })).toBe(
			`$m="$env:TEMP\\neodesk-companion.msi"; Invoke-WebRequest -UseBasicParsing 'https://x/o''hara.msi' -OutFile $m; Start-Process msiexec.exe -Wait -ArgumentList '/i', ('"' + $m + '"'), '/qn', 'SERVER=support.example.com:21116', 'KEY="a b"', 'TOKEN=0123456789abcdef0123456789abcdef'; Remove-Item $m -Force`
		);
	});

	test('another folder takes a token made for its own folder out, one without a folder stays', () => {
		const made = { '5': 'token-for-five', '7': 'token-for-seven' };
		expect(tokenForFolder('token-for-five', '6', made)).toBe('');
		expect(tokenForFolder('token-for-five', '0', made)).toBe('');
		expect(tokenForFolder('token-for-five', '7', made)).toBe('token-for-seven');
		// Back from a folder without one
		expect(tokenForFolder('', '5', made)).toBe('token-for-five');
		expect(tokenForFolder('token-typed-in', '6', made)).toBe('token-typed-in');
	});

	test('a token has the form the server takes', () => {
		expect(tokenLooksRight('0123456789abcdef0123456789abcdef')).toBe(true);
		expect(tokenLooksRight('  0123456789abcdef  ')).toBe(true);
		expect(tokenLooksRight('short')).toBe(false);
		expect(tokenLooksRight('0123456789abcdef 0123')).toBe(false);
	});
});
