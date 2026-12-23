/**
 * What the account may do across the Wazuh connections, as the list
 * answered it: serverWide is an account of the whole server, which makes
 * connections of the server and the server-wide choices of an
 * organization's connection (its group, the whole manager, the content
 * pack, the API event mode and the indexer login on a Wazuh several
 * organizations may share). The sections hide what the server would
 * refuse an organization's admin.
 */
export const wazuhReach = $state({ serverWide: false });

/** An organization's connection on a Wazuh it may share: one agent group */
export function oneGroup(connection: { scope: string; whole_manager?: boolean }) {
	return connection.scope === 'organization' && !connection.whole_manager;
}

/**
 * Whether a server-wide choice of this connection (the content pack, the
 * API event mode) is out of the account's hands: an organization's
 * connection on a Wazuh it may share, for an account that isn't
 * server-wide.
 */
export function serverOnly(
	connection: { scope: string; whole_manager?: boolean },
	reach: { serverWide: boolean } = wazuhReach
) {
	return !reach.serverWide && oneGroup(connection);
}

/**
 * Whether the event settings offer a mode: the API mode only to whom it
 * isn't server-only, or while the connection is in it already, so its
 * state still shows.
 */
export function offersEventMode(mode: string, current: string, onlyServer: boolean) {
	return mode !== 'api' || !onlyServer || current === 'api';
}

/**
 * What the pack section shows for the pack's next action: its docs, the
 * note that the action is a server-wide account's, the buttons, or
 * nothing when there is no action.
 */
export function packCommands(
	action: string | null | undefined,
	onlyServer: boolean
): 'server_only' | 'buttons' | 'none' {
	if (!action) return 'none';
	return onlyServer ? 'server_only' : 'buttons';
}
