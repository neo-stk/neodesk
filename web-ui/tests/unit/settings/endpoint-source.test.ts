// @vitest-environment node
/**
 * The line under an empty address in Settings › General says where the
 * address in use comes from: a value of the server's environment names its
 * variable.
 */
import { ENDPOINT_VARIABLES, emptyEndpointLine } from '#lib/settings/general.ts';

describe('emptyEndpointLine', () => {
	it('names RELAY_SERVERS for the address the Docker installer wrote, not "found automatically"', () => {
		const line = emptyEndpointLine({
			value: 'neodesk.example.com',
			source: 'relay_servers',
			variable: ENDPOINT_VARIABLES.host,
			clearedHere: false
		});
		expect(line).toContain('RELAY_SERVERS');
		expect(line).not.toContain('automatically');
	});

	it('names the variable of an environment value', () => {
		const line = emptyEndpointLine({
			value: 'neodesk.example.com',
			source: 'env',
			variable: ENDPOINT_VARIABLES.host,
			clearedHere: false
		});
		expect(line).toContain('PUBLIC_SERVER_ID');
	});
});
