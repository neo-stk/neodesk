import type { PackStatus } from '#lib/api/wazuh.ts';

export const packSectionID = 'wazuh-pack';

export const packStageIds = [
	'start',
	'version',
	'read',
	'declare',
	'baseline',
	'snapshot',
	'upload',
	'remove',
	'read_back',
	'validate',
	'warnings',
	'logtest',
	'load',
	'restore',
	'record',
	'recover'
] as const;

export const packTones = {
	not_installed: 'neutral',
	installed: 'good',
	update_available: 'neutral',
	unchanged: 'good',
	removed: 'good',
	partial: 'warning',
	running: 'waiting',
	restart: 'waiting',
	restore: 'danger',
	cluster: 'waiting',
	refused: 'warning',
	failed: 'danger'
} as const;

type PackState = keyof typeof packTones;
export type PackAction = 'install' | 'update' | 'install_again' | 'remove';

/** The lines that declare lists in a manager's ossec.conf */
export function declarations(lists: readonly string[]): string {
	return lists.map((name) => `<list>etc/lists/${name}</list>`).join('\n');
}

export function packView(status: PackStatus) {
	const { installed, run, restart } = status;
	const result = run?.result;
	const listLines = declarations(installed?.missing_lists ?? []);
	const view = (state: PackState, action: PackAction | null) => ({ state, action, listLines });

	if (status.running) return view('running', null);
	if (status.interrupted) return view('restore', null);
	if (restart && restart.loaded !== 'loaded') return view(restart.nodes.length ? 'cluster' : 'restart', null);
	if (result === 'failed' || result === 'refused')
		return view(result, installed ? 'install_again' : 'install');
	if (listLines || installed?.partial.length || installed?.workers_missing_lists.length)
		return view('partial', 'install_again');
	if (status.update_available) return view('update_available', 'update');
	if (installed) return view(result === 'unchanged' ? 'unchanged' : 'installed', 'remove');
	if (
		result === 'removed' ||
		(result === 'restart_needed' && run?.operation === 'uninstall') ||
		restart?.operation === 'uninstall'
	)
		return view('removed', 'install');
	return view('not_installed', 'install');
}

export function packFiles(status: PackStatus, removing: boolean) {
	const shipped = status.shipped.files.filter((name) => name.endsWith('.xml'));
	const installed = (status.installed?.files ?? [])
		.filter((file) => file.kind !== 'lists')
		.map((file) => file.name);
	return [...new Set(removing ? [...installed, ...shipped] : shipped)];
}

// One request at a time. While idle, keep listening for runs started
// elsewhere. Only active runs need frequent updates.
export function watchPack(
	read: (signal: AbortSignal) => Promise<PackStatus>,
	update: (status: PackStatus) => void,
	failed: (error: unknown) => void
) {
	let controller: AbortController | undefined;
	let timer: ReturnType<typeof setTimeout>;
	let stopped = false;
	let delay = 30_000;

	async function refresh() {
		if (stopped) return;
		clearTimeout(timer);
		controller?.abort();
		const request = new AbortController();
		controller = request;
		try {
			const status = await read(request.signal);
			if (request.signal.aborted) return;
			update(status);
			delay = status.running ? 2_000 : 30_000;
		} catch (error) {
			if (!request.signal.aborted) failed(error);
		} finally {
			if (!request.signal.aborted) timer = setTimeout(refresh, delay);
		}
	}

	void refresh();
	return {
		refresh,
		stop() {
			stopped = true;
			clearTimeout(timer);
			controller?.abort();
		}
	};
}

export function packStageLabel(stage: { id: string; state: string }) {
	if (stage.state !== 'waiting') return `wazuh.stage_${stage.state}`;
	return stage.id === 'declare' || stage.id === 'load'
		? 'wazuh_pack.stage_waiting_for_you'
		: 'wazuh_pack.stage_waiting';
}
