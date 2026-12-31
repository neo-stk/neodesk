/**
 * The commands of Devices › Add computers › Server (A282): install NeoDesk
 * Headless on a server without a desktop, Linux or Windows (Server Core
 * too), and join it, with an invite link or a rollout token. The client
 * takes exactly these flags (neodesk-client src/headless.rs):
 *
 *   sudo neodesk --join "<link>" [--shell-user <account>] [--allow-root-shell]
 *   sudo neodesk --enroll --server <host[:port]> --key <key> --token <token>
 *                [--api <url>] [--group <folder>] [--shell-user <account>]
 *
 * On Windows the same flags go to the installed neodesk.exe in an elevated
 * PowerShell; the zip's install.ps1 puts it in Program Files\NeoDesk
 * Headless (neodesk-client packaging/headless/windows/install.ps1).
 *
 * Tested in tests/unit/devices-area/headless-command.test.ts.
 */

/** The systems the Server tab has commands for */
export type HeadlessSystem = 'linux' | 'windows';

/** An account name the client takes: the server's rule (api/shell.go) */
export function validShellUser(name: string): boolean {
	return /^[A-Za-z0-9_][A-Za-z0-9_.@$\\-]{0,63}$/.test(name);
}

/**
 * Whether the account is the one with every right: root, and on Windows
 * SYSTEM under its names (the client's is_root_name, the server's
 * shellIsRoot)
 */
export function isRootUser(name: string, system: HeadlessSystem = 'linux'): boolean {
	const n = name.trim();
	if (n === 'root') return true;
	return system === 'windows' && ['system', 'localsystem'].includes(n.toLowerCase());
}

/** A value for a POSIX shell: as it is when it is plain, else in single quotes */
export function shellQuote(value: string): string {
	if (/^[A-Za-z0-9_./:@%+=,-]+$/.test(value)) return value;
	return `'${value.replaceAll("'", `'\\''`)}'`;
}

/** A value for PowerShell: as it is when it is plain, else in single quotes */
export function psQuote(value: string): string {
	if (/^[A-Za-z0-9_./:][A-Za-z0-9_./:-]*$/.test(value)) return value;
	return `'${value.replaceAll("'", "''")}'`;
}

/** The installed program of each system, and how its values are quoted */
const RUN: Record<HeadlessSystem, { program: string[]; quote: (value: string) => string }> = {
	linux: { program: ['sudo', 'neodesk'], quote: shellQuote },
	windows: { program: ['&', '"$env:ProgramFiles\\NeoDesk Headless\\neodesk.exe"'], quote: psQuote }
};

function shellFlags(user: string, system: HeadlessSystem): string[] {
	const name = user.trim();
	if (!name) return [];
	return ['--shell-user', RUN[system].quote(name)];
}

/**
 * The join with an invite link; without an account the shell runs as the
 * one that ran sudo, or on Windows the elevated prompt's. With an http link
 * the line has the server's key, and its API address when there is one to name.
 */
export function joinCommand(
	link: string,
	user = '',
	system: HeadlessSystem = 'linux',
	server = { key: '', api: '' }
): string {
	const { program, quote } = RUN[system];
	const parts = [...program, '--join', quote(link.trim())];
	if (server.key && link.trim().startsWith('http:')) {
		parts.push('--key', quote(server.key));
		if (server.api) parts.push('--api', quote(server.api));
	}
	return [...parts, ...shellFlags(user, system)].join(' ');
}

export interface EnrollValues {
	idServer: string;
	key: string;
	api: string;
	token: string;
	/** A folder id; 0 for none */
	group: number;
}

/** The join with an enrollment or rollout token, for many servers at once */
export function enrollCommand(v: EnrollValues, user = '', system: HeadlessSystem = 'linux'): string {
	const { program, quote } = RUN[system];
	const parts = [...program, '--enroll', '--server', quote(v.idServer.trim()), '--key', quote(v.key.trim())];
	if (v.api.trim()) parts.push('--api', quote(v.api.trim()));
	parts.push('--token', quote(v.token.trim() || '<token>'));
	if (v.group > 0) parts.push('--group', String(v.group));
	return [...parts, ...shellFlags(user, system)].join(' ');
}

export interface InstallCommand {
	system: string;
	label: string;
	command: string;
}

/** The install commands of the three Linux packages, by system family */
export const INSTALL_COMMANDS: readonly InstallCommand[] = [
	{
		system: 'headless.install_debian',
		label: 'Debian, Ubuntu',
		command: 'sudo apt install ./neodesk-headless_*_amd64.deb'
	},
	{
		system: 'headless.install_rhel',
		label: 'RHEL, Fedora, Rocky Linux, AlmaLinux',
		command: 'sudo dnf install ./neodesk-headless-*.x86_64.rpm'
	},
	{
		system: 'headless.install_other',
		label: 'Other Linux: the portable package',
		command: 'tar xzf neodesk-headless-*-linux-x86_64.tar.gz && sudo ./neodesk-headless-*/install.sh'
	}
];

/**
 * The install command of the Windows zip, in an elevated PowerShell in the
 * download's folder: unpack it and run its install script, which sets up
 * the service. ConPTY, which the terminal needs, came with Windows Server
 * 2019.
 */
export const WINDOWS_INSTALL_COMMANDS: readonly InstallCommand[] = [
	{
		system: 'headless.install_windows',
		label: 'Windows Server 2019 or later, Server Core too',
		command:
			'Expand-Archive .\\neodesk-headless-*-windows-x86_64.zip .\\neodesk-headless -Force; ' +
			'powershell -ExecutionPolicy Bypass -File (Get-Item .\\neodesk-headless\\*\\install.ps1).FullName'
	}
];

/** Where the packages are */
export const RELEASES_URL = 'https://github.com/neo-stk/neodesk-client/releases';
