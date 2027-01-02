/**
 * The silent install of NeoDesk Companion as the Silent install tab shows
 * it: the MSI properties and the msiexec command. The same rules as
 * console/routes/silentinstall/msi.go, which writes install.cmd;
 * tested in tests/unit/devices-area/silent-install-command.test.ts.
 *
 * Property contract with the client's MSI:
 *   SERVER  ID server, host[:port]
 *   KEY     the server's public key
 *   API     API address (https://SERVER when left out)
 *   TOKEN   enrollment token
 *   GROUP   folder id or name; the token's own folder wins
 */

export const MSI_NAME = 'neodesk-companion.msi';

export interface SilentInstallValues {
	idServer: string;
	key: string;
	api: string;
	token: string;
	/** A folder id; 0 for none */
	group: number;
}

/** A value as msiexec takes it: as it is without a space or quote, else quoted with quotes doubled */
export function msiValue(value: string): string {
	if (value !== '' && !/[\s"]/.test(value)) return value;
	return `"${value.replaceAll('"', '""')}"`;
}

/** The properties in the contract's order, empty ones left out */
export function properties(v: SilentInstallValues): { name: string; value: string }[] {
	const list = [
		{ name: 'SERVER', value: v.idServer.trim() },
		{ name: 'KEY', value: v.key.trim() },
		{ name: 'API', value: v.api.trim() },
		{ name: 'TOKEN', value: v.token.trim() },
		{ name: 'GROUP', value: v.group > 0 ? String(v.group) : '' }
	];
	return list.filter((p) => p.value !== '');
}

/** msiexec /i neodesk-companion.msi /qn SERVER=... KEY=... API=... TOKEN=... [GROUP=...] */
export function installCommand(v: SilentInstallValues): string {
	return [
		'msiexec',
		'/i',
		MSI_NAME,
		'/qn',
		...properties(v).map((p) => `${p.name}=${msiValue(p.value)}`)
	].join(' ');
}

/** The PowerShell line that downloads the MSI and installs it */
export function powershellCommand(downloadUrl: string, v: SilentInstallValues): string {
	const quoted = (text: string) => `'${text.replaceAll("'", "''")}'`;
	const args = properties(v).map((p) => quoted(`${p.name}=${msiValue(p.value)}`));
	// Start-Process joins its arguments with spaces and quotes none of them
	return [
		`$m="$env:TEMP\\${MSI_NAME}"`,
		`Invoke-WebRequest -UseBasicParsing ${quoted(downloadUrl)} -OutFile $m`,
		`Start-Process msiexec.exe -Wait -ArgumentList ${["'/i'", `('"' + $m + '"')`, "'/qn'", ...args].join(', ')}`,
		'Remove-Item $m -Force'
	].join('; ');
}

/**
 * The token to show once `folder` is chosen. A token's own folder wins over
 * GROUP, so one made here for another folder gives way to the one made for
 * this folder, or to none. An empty field gets this folder's token as well. `made` has the tokens made with a folder, by it.
 */
export function tokenForFolder(
	token: string,
	folder: string,
	made: Readonly<Record<string, string>>
): string {
	const typed = token.trim();
	return !typed || Object.values(made).includes(typed) ? (made[folder] ?? '') : token;
}

/** A token as the server takes one: 16 to 128 letters, digits, - and _ */
export function tokenLooksRight(token: string): boolean {
	return /^[A-Za-z0-9_-]{16,128}$/.test(token.trim());
}

/** The processors the release has MSIs for, as words: x86_64 is "64-bit (x64)", aarch64 "ARM64" */
export const ARCH_LABEL: Readonly<Record<string, string>> = {
	x86_64: 'silent_install.arch_x64',
	aarch64: 'silent_install.arch_arm64'
};
