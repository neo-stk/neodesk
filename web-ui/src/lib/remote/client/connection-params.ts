/**
 * Normalize Go /api/health `connection` snapshot for the Viewer's timeouts.
 */

/** The server's connection settings, as the client reads them */
export interface RDConnectionSettings {
	p2p_fallback_ms: number;
	/** The oldest key exchange version the server accepts: a device that offers only older ones is refused */
	min_kx_version: number;
}

/** How long the client waits for the rendezvous and relay answers */
export interface RDConnectTimeouts {
	rendezvousMs: number;
	signalRelayMs: number;
	connection: RDConnectionSettings;
}

const DEFAULTS: RDConnectionSettings = {
	p2p_fallback_ms: 2000,
	min_kx_version: 0
};

function isRecord(value: unknown): value is Record<string, unknown> {
	return typeof value === 'object' && value !== null;
}

/**
 * @param connection - the `connection` object of /api/health (anything else reads as empty)
 */
function normalizeConnection(connection: unknown): RDConnectionSettings {
	const src: Record<string, unknown> = connection && isRecord(connection) ? connection : {};
	const fallbackRaw = Number(src.p2p_fallback_ms);
	const minKx = Number(src.min_kx_version);
	return {
		p2p_fallback_ms:
			Number.isFinite(fallbackRaw) && fallbackRaw >= 0 ? fallbackRaw : DEFAULTS.p2p_fallback_ms,
		min_kx_version: Number.isInteger(minKx) && minKx > 0 ? minKx : 0
	};
}

/**
 * Browser Web Remote always force-relays; still size waits from server fallback.
 */
function resolveConnectTimeouts(connection: unknown): RDConnectTimeouts {
	const normalized = normalizeConnection(connection);
	const waitMs = Math.max(15000, normalized.p2p_fallback_ms + 10000);
	return {
		rendezvousMs: waitMs,
		signalRelayMs: waitMs,
		connection: normalized
	};
}

export const RDConnectionParams = {
	DEFAULTS,
	normalizeConnection,
	resolveConnectTimeouts
};
