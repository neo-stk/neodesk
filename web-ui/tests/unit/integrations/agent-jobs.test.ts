/**
 * A device's agent on each connection that sees it. The device route
 * leaves out the name and id of a connection the account isn't told.
 */
import { cleanup, render, screen } from '@testing-library/svelte';
import { afterEach, expect, test, vi } from 'vitest';
import type { AgentJobState } from '../../../src/lib/api/wazuh.ts';

vi.mock('#lib/state/session.svelte.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/state/session.svelte.ts')>()),
	can: () => true
}));

import AgentJobs from '../../../src/lib/integrations/wazuh/AgentJobs.svelte';

afterEach(cleanup);

const job = (connection_id: string, connection_name: string): AgentJobState => ({
	connection_id,
	connection_name,
	state: 'missing',
	code: '',
	message: '',
	agent_id: '',
	version: '',
	requested_by: '',
	requested_at: 0,
	updated_at: 0,
	rollout: null,
	upgrade: null,
	agents_sync: true,
	former_server: false
});

test('shows every agent, also of several connections without a name and id, and actions only on the named one', () => {
	render(AgentJobs, {
		id: 'DEV1',
		states: [job('', ''), job('', ''), job('wzc_a', 'Acme Wazuh')],
		onchange: () => {}
	});
	expect(screen.getAllByRole('region')).toHaveLength(3);
	expect(screen.getAllByRole('heading', { name: 'wazuh_agents.agent' })).toHaveLength(2);
	expect(screen.getAllByRole('button', { name: 'wazuh_rollout.action_install' })).toHaveLength(1);
});
