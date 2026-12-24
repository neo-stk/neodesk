// @vitest-environment node
/**
 * The sign-in tag of an account on the Users page. An account SCIM made
 * signs in through single sign-on, so it carries the SSO tag, not the raw
 * provider name "scim".
 */
import { describe, expect, test } from 'vitest';
import { providerLabelKey } from '../../../src/lib/people/users.ts';

describe('the sign-in tag', () => {
	test('an account SCIM made has the single sign-on tag', () => {
		expect(providerLabelKey('scim')).toBe('users.provider_oidc');
	});

	test('the other providers keep their own', () => {
		expect(providerLabelKey('saml')).toBe('users.provider_saml');
		expect(providerLabelKey('oidc')).toBe('users.provider_oidc');
		expect(providerLabelKey('ldap')).toBe('users.provider_ldap');
		expect(providerLabelKey('local')).toBe('users.provider_local');
	});
});
