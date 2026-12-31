// @vitest-environment node
/**
 * Devices › Add computers › Server (A282): the join commands of NeoDesk
 * Headless take exactly the client's flags, quoted for a POSIX shell on
 * Linux and for PowerShell on Windows.
 */
import { describe, expect, test } from 'vitest';
import {
	WINDOWS_INSTALL_COMMANDS,
	enrollCommand,
	isRootUser,
	joinCommand,
	psQuote,
	shellQuote,
	validShellUser
} from '../../../src/lib/devices-area/add/headless-command.ts';

describe('the commands of a server without a desktop', () => {
	test('join with an invite link, the shell user only when given', () => {
		expect(joinCommand('https://sup.example.com/join/ABCD2345')).toBe(
			'sudo neodesk --join https://sup.example.com/join/ABCD2345'
		);
		expect(joinCommand(' https://sup.example.com/join/ABCD2345 ', ' ops ')).toBe(
			'sudo neodesk --join https://sup.example.com/join/ABCD2345 --shell-user ops'
		);
		expect(joinCommand('https://x/join/A', 'LAB\\admin')).toBe(
			"sudo neodesk --join https://x/join/A --shell-user 'LAB\\admin'"
		);
	});

	test('an http link goes with the key and the API address of the server', () => {
		const key = 'AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=';
		const api = 'http://192.168.1.5:21121';
		const link = 'http://desk.lan:5000/join/ABCD2345';
		expect(joinCommand(link, 'ops', 'linux', { key, api: '' })).toBe(
			`sudo neodesk --join ${link} --key ${key} --shell-user ops`
		);
		expect(joinCommand(link, 'ops', 'linux', { key, api })).toBe(
			`sudo neodesk --join ${link} --key ${key} --api ${api} --shell-user ops`
		);
		expect(joinCommand(link)).toBe(`sudo neodesk --join ${link}`);
		expect(joinCommand('https://sup.example.com/join/ABCD2345', '', 'linux', { key, api })).toBe(
			'sudo neodesk --join https://sup.example.com/join/ABCD2345'
		);
	});

	test('enroll with a token: server, key, api, token, folder, then the user', () => {
		const v = {
			idServer: 'sup.example.com:21116',
			key: 'abc+/=',
			api: 'https://sup.example.com',
			token: 'tok_123',
			group: 0
		};
		expect(enrollCommand(v)).toBe(
			'sudo neodesk --enroll --server sup.example.com:21116 --key abc+/= --api https://sup.example.com --token tok_123'
		);
		expect(enrollCommand({ ...v, api: '', token: '', group: 12 }, 'ops')).toBe(
			"sudo neodesk --enroll --server sup.example.com:21116 --key abc+/= --token '<token>' --group 12 --shell-user ops"
		);
	});

	test('quotes what the shell would read differently', () => {
		expect(shellQuote('plain-1.2')).toBe('plain-1.2');
		expect(shellQuote("it's")).toBe("'it'\\''s'");
		expect(shellQuote('a b')).toBe("'a b'");
	});

	test('account names follow the server and the client', () => {
		for (const ok of ['ops', 'deploy-1', 'LAB\\admin', 'anna@corp', '_x'])
			expect(validShellUser(ok), ok).toBe(true);
		for (const bad of ['', '-x', 'a b', 'a;b', 'x'.repeat(65)]) expect(validShellUser(bad), bad).toBe(false);
	});
});

describe('the commands of a Windows server', () => {
	const exe = '& "$env:ProgramFiles\\NeoDesk Headless\\neodesk.exe"';

	test('join runs the installed neodesk.exe, the account quoted for PowerShell', () => {
		expect(joinCommand('https://sup.example.com/join/ABCD2345', '', 'windows')).toBe(
			`${exe} --join https://sup.example.com/join/ABCD2345`
		);
		expect(joinCommand('https://x/join/A', 'CORP\\admin', 'windows')).toBe(
			`${exe} --join https://x/join/A --shell-user 'CORP\\admin'`
		);
		expect(joinCommand('https://x/join/A', 'ops', 'windows')).toBe(
			`${exe} --join https://x/join/A --shell-user ops`
		);
	});

	test('an http link goes with the key and the API address of the server, quoted for PowerShell', () => {
		const key = 'AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=';
		const api = 'http://192.168.1.5:21121';
		const link = 'http://desk.lan:5000/join/ABCD2345';
		expect(joinCommand(link, 'ops', 'windows', { key, api: '' })).toBe(
			`${exe} --join ${link} --key '${key}' --shell-user ops`
		);
		expect(joinCommand(link, '', 'windows', { key, api })).toBe(
			`${exe} --join ${link} --key '${key}' --api ${api}`
		);
		expect(joinCommand('https://x/join/A', '', 'windows', { key, api })).toBe(
			`${exe} --join https://x/join/A`
		);
	});

	test('enroll takes the same flags, the key and the placeholder quoted', () => {
		const v = { idServer: 'sup.example.com:21116', key: 'abc+/=', api: '', token: '', group: 3 };
		expect(enrollCommand(v, 'ops', 'windows')).toBe(
			`${exe} --enroll --server sup.example.com:21116 --key 'abc+/=' --token '<token>' --group 3 --shell-user ops`
		);
	});

	test('quotes what PowerShell would read differently', () => {
		expect(psQuote('plain-1.2')).toBe('plain-1.2');
		expect(psQuote("it's")).toBe("'it''s'");
		expect(psQuote('a,b')).toBe("'a,b'");
		expect(psQuote('@x')).toBe("'@x'");
		expect(psQuote('-x')).toBe("'-x'");
		expect(psQuote('$env:x')).toBe("'$env:x'");
	});

	test('SYSTEM counts as root on Windows only', () => {
		for (const name of ['root', 'SYSTEM', 'system', 'LocalSystem'])
			expect(isRootUser(name, 'windows'), name).toBe(true);
		expect(isRootUser('admin', 'windows')).toBe(false);
		expect(isRootUser('system', 'linux')).toBe(false);
		expect(isRootUser(' root ', 'linux')).toBe(true);
	});

	test('the zip is unpacked and its install script run', () => {
		const command = WINDOWS_INSTALL_COMMANDS[0]?.command ?? '';
		expect(command).toContain('Expand-Archive .\\neodesk-headless-*-windows-x86_64.zip');
		expect(command).toContain('-File (Get-Item .\\neodesk-headless\\*\\install.ps1).FullName');
	});
});
