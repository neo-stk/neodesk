import * as v from 'valibot';
import { Text } from './client.ts';

/** A new key an enrolled computer brought to an invite (a reinstall or a reset makes one) */
export const KeyRequest = v.object({
	hostname: Text,
	platform: Text,
	ip: Text,
	requested_at: Text,
	fingerprint: Text,
	/** The hash of the whole key: an approval names the key by it */
	key_hash: Text,
	/** Where and when another key came from that waited before this one, '' for none */
	earlier_ip: v.optional(v.nullable(v.string()), ''),
	earlier_at: v.optional(v.nullable(v.string()), '')
});
export type KeyRequest = v.InferOutput<typeof KeyRequest>;
