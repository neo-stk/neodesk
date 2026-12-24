// @vitest-environment node
/**
 * The product line of a bundle's download page after the app rename:
 * Desktop for agent-client and the old rdclient bundles, the Companion for
 * the rest.
 */
import { describe, expect, test } from 'vitest';
import { bundleProductKey } from '../../../src/lib/public/bundle-product.ts';

describe('the product a download page offers', () => {
	test('agent-client, desktop and old rdclient bundles offer NeoDesk Desktop', () => {
		for (const type of ['agent-client', 'desktop', 'rdclient', 'RdClient'])
			expect(bundleProductKey(type), type).toBe('download.product_desktop');
	});

	test('support agent and Companion bundles, and unknown types, offer NeoDesk Companion', () => {
		for (const type of ['support-agent', 'companion', 'neodesk-support', '', null, undefined])
			expect(bundleProductKey(type), String(type)).toBe('download.product_companion');
	});
});
