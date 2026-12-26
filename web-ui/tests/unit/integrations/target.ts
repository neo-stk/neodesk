import type { Target } from '../../../src/lib/api/integrations.ts';

/** A webhook target as the server lists it */
export function target(over: Partial<Target> = {}): Target {
	return {
		id: 'int_1',
		kind: 'webhook',
		name: 'Hook',
		url: 'https://hooks.example.com:8443/neodesk',
		events: ['alert.raised'],
		scope_type: '',
		scope_id: '',
		headers: {},
		secret: '',
		secrets: {},
		settings: {},
		enabled: true,
		disabled_reason: '',
		notice: '',
		failures: 0,
		failing_since: null,
		last_success_at: null,
		last_failure_at: null,
		created_by: 'admin',
		created_at: null,
		updated_at: null,
		...over
	} as Target;
}
