/**
 * Addresses as people type them: web addresses, IP addresses and ranges,
 * and a host with its port.
 */

/** Whether a text is an http or https address with a host */
export function isHttpUrl(raw: string): boolean {
	try {
		const u = new URL(raw);
		return (u.protocol === 'http:' || u.protocol === 'https:') && !!u.hostname;
	} catch {
		return false;
	}
}

export function ipv4(text: string): boolean {
	const parts = text.split('.');
	return parts.length === 4 && parts.every((p) => /^\d{1,3}$/.test(p) && Number(p) <= 255);
}

export function ipv6(text: string): boolean {
	if (!/^[0-9a-fA-F:.]+$/.test(text) || !text.includes(':')) return false;
	try {
		return new URL(`http://[${text}]/`).hostname.length > 2;
	} catch {
		return false;
	}
}

/** An IP address, or a range in CIDR notation (192.168.1.0/24, 2001:db8::/32) */
export function isAddressRange(text: string): boolean {
	const [address = '', bits, ...rest] = text.split('/');
	if (rest.length) return false;
	const v4 = ipv4(address);
	if (!v4 && !ipv6(address)) return false;
	if (bits === undefined) return true;
	return /^\d{1,3}$/.test(bits) && Number(bits) <= (v4 ? 32 : 128);
}

/** "host:port", "[v6]:port" or a URL to { host, port } */
export function splitHostPort(value: string, fallbackPort: number): { host: string; port: number } {
	const v = String(value || '')
		.trim()
		.replace(/^[a-z][a-z0-9+.-]*:\/\//i, '')
		.replace(/\/.*$/, '');
	if (!v) return { host: '', port: fallbackPort };
	const v6 = /^\[([^\]]+)\](?::(\d+))?$/.exec(v);
	if (v6) return { host: v6[1] ?? '', port: v6[2] ? Number(v6[2]) : fallbackPort };
	const parts = v.split(':');
	if (parts.length === 2 && /^\d+$/.test(parts[1] ?? ''))
		return { host: parts[0] ?? '', port: Number(parts[1]) };
	return { host: v, port: fallbackPort };
}
