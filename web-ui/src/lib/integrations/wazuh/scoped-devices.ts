import { listDevices } from '#lib/api/devices.ts';
import { listOrgDevices } from '#lib/api/orgs.ts';
import type { Connection } from '#lib/api/wazuh.ts';

/** Whether the account may pick one of a connection's devices for an agent (listScopedDevices) */
export function canListScopedDevices(
	connection: Pick<Connection, 'scope'>,
	can: (permission: string) => boolean
): boolean {
	return can('device.view') && (connection.scope === 'server' || can('user.view'));
}

export async function listScopedDevices(connection: Connection, signal: AbortSignal) {
	const [devices, members] = await Promise.all([
		listDevices({}, signal),
		connection.scope === 'organization' ? listOrgDevices(connection.org_id, signal) : null
	]);
	const memberIds = members && new Set(members.map((device) => device.device_id));
	return devices.filter(
		(device) =>
			!device.remote_target &&
			!device.soft_deleted &&
			device.device_type !== 'quick_support' &&
			(!memberIds || memberIds.has(device.id))
	);
}
