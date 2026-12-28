/**
 * What the pages /join/<code> and /s/<code> offer the visitor's computer:
 * one main action (a download, or a command to paste on Linux), the steps
 * that go with it, and the other downloads folded away below.
 *
 * - Windows: the exe for the processor (x64 when it can't tell).
 * - macOS: the disk image for Apple chips first; browsers on a Mac do not
 *   tell the processor, so the Intel one is in the other downloads.
 * - Linux, invite: the install command (it picks the system's package itself).
 * - Linux, quick support: the run command (portable package, no root).
 * - A phone, a tablet or an unknown system: no main action, every
 *   download listed.
 */

import type { PublicCode, PublicDownload } from '#lib/api/onboard.ts';
import type { ThisComputer } from './detect.ts';

export type MainAction =
	{ kind: 'download'; download: PublicDownload } | { kind: 'command'; command: string } | { kind: 'none' };

/** The main action for this computer */
export function mainAction(code: PublicCode, mine: ThisComputer | null): MainAction {
	if (!mine) return { kind: 'none' };
	if (mine.platform === 'linux') {
		const command = code.kind === 'join' ? code.install_command : code.run_command;
		// Without packages there is nothing the command could install
		if (command && code.downloads.some((d) => d.os === 'linux')) return { kind: 'command', command };
		return { kind: 'none' };
	}
	const forOs = code.downloads.filter((d) => d.os === mine.platform);
	const pick =
		mine.platform === 'macos'
			? (forOs.find((d) => d.arch === 'arm64') ?? forOs[0])
			: (forOs.find((d) => d.arch === (mine.arch ?? 'x64')) ?? forOs.find((d) => d.arch === 'x64'));
	return pick ? { kind: 'download', download: pick } : { kind: 'none' };
}

/** The downloads that are not the main action */
export function otherDownloads(code: PublicCode, main: MainAction): PublicDownload[] {
	return code.downloads.filter((d) => !(main.kind === 'download' && main.download.url === d.url));
}

/** The console is reached over plain HTTP: the page and the client warn */
export function isInsecure(code: PublicCode, protocol: string): boolean {
	return !code.server.https || protocol === 'http:';
}

/**
 * The language keys of the steps for the kind and system (below
 * onboard.public): three on Windows, four on a Mac. Linux has its command
 * with one line, and a phone gets no steps. format is the download's: the
 * Windows exe's permission prompt shows Windows Command Processor by
 * Microsoft Windows, only the MSI's names the publisher, so an MSI gets
 * the step that says to check for it.
 */
export function stepKeys(
	kind: PublicCode['kind'],
	platform: ThisComputer['platform'] | null,
	format?: string,
	app: App = 'companion'
): string[] {
	const count = platform === 'windows' ? 3 : platform === 'macos' ? 4 : 0;
	const prefix = kind === 'join' ? 'onboard.public.join_steps_' : 'onboard.public.support_steps_';
	return Array.from({ length: count }, (_, i) => {
		if (kind !== 'join') return `${prefix}${platform}_${i + 1}`;
		if (platform === 'macos') return appKey(`${prefix}macos_${i + 1}`, app);
		if (i < 2) return `${prefix}windows_${i + 1}`;
		return appKey(`${prefix}windows_${format === 'msi' ? 'msi_' : ''}3`, app);
	});
}

/**
 * The three steps of an invite, as the welcome mail has them: download and
 * open NeoDesk, click Install, done.
 */
export function welcomeSteps(app: App): string[] {
	return [
		appKey('onboard.public.welcome_step_1', app),
		'onboard.public.welcome_step_2',
		'onboard.public.welcome_step_3'
	];
}

export type App = PublicDownload['app'];

/** An app's product name, the same in every language */
export const APP_NAMES: Record<App, string> = {
	companion: 'NeoDesk Companion',
	desktop: 'NeoDesk Desktop'
};

/**
 * The app the page's texts name: the one the main download installs. The
 * Linux command of an invite installs NeoDesk Desktop, the one of quick support
 * starts the Companion's tar.gz where there is one. Without a main action it is the app the
 * page was asked for.
 */
export function pageApp(code: PublicCode, main: MainAction, mine: ThisComputer | null): App {
	if (main.kind === 'download') return main.download.app;
	const linux = code.downloads.filter((d) => d.os === 'linux' && d.arch === (mine?.arch ?? 'x64'));
	if (main.kind === 'command' && linux.length)
		return linux.some((d) => d.app === 'companion') ? 'companion' : 'desktop';
	return code.app === 'desktop' ? 'desktop' : 'companion';
}

/** The key of an invite text that names the app: NeoDesk Desktop has its own */
export function appKey(key: string, app: App): string {
	return app === 'desktop' ? `${key}_desktop` : key;
}

/** The label of the main download button: it names the app the file installs */
export function downloadLabel(app: App): string {
	return app === 'desktop' ? 'onboard.public.download_join' : 'onboard.public.download_support';
}

/** A mailto: link that sends this page's address to oneself */
export function mailMyself(subject: string, url: string): string {
	return `mailto:?subject=${encodeURIComponent(subject)}&body=${encodeURIComponent(url)}`;
}

/** "Windows x64", "macOS Apple chip", "Linux arm64 (rpm)" */
export function downloadTitle(d: PublicDownload, words: { apple: string; intel: string }): string {
	if (d.os === 'macos') return `macOS ${d.arch === 'arm64' ? words.apple : words.intel}`;
	const os = d.os === 'windows' ? 'Windows' : 'Linux';
	return d.os === 'linux' ? `${os} ${d.arch} (${d.format})` : `${os} ${d.arch}`;
}
