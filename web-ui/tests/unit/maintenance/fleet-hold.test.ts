// @vitest-environment node
import { describe, expect, test } from 'vitest';
import { canHold, holdByDefault, holdChosen } from '../../../src/lib/maintenance/fleet-hold.ts';

describe('hold alerts while a fleet task runs', () => {
	test('update and restart tasks hold by default, install and script do not', () => {
		expect(holdByDefault('update')).toBe(true);
		expect(holdByDefault('restart')).toBe(true);
		expect(holdByDefault('install')).toBe(false);
		expect(holdByDefault('script')).toBe(false);
	});
	test('only the four types offer it, repeating tasks too (#618)', () => {
		expect(canHold('script')).toBe(true);
		expect(canHold('install')).toBe(true);
		expect(canHold('update')).toBe(true);
		expect(canHold('file_deploy')).toBe(false);
		expect(canHold('registry')).toBe(false);
	});
	test("what the person chose wins over the type's default", () => {
		expect(holdChosen('update', null)).toBe(true);
		expect(holdChosen('update', false)).toBe(false);
		expect(holdChosen('script', true)).toBe(true);
		expect(holdChosen('registry', true)).toBe(false);
	});
});

describe('the maintenance events in Settings, Integrations', () => {
	test('have their own names and group, not their raw type', async () => {
		const { eventLabel, eventGroupLabel } = await import('../../../src/lib/integrations/words.ts');
		expect(eventLabel('maintenance.started')).toBe('Maintenance window started');
		expect(eventLabel('alert.summary')).toBe('Quiet hours summary');
		expect(eventGroupLabel('maintenance')).toBe('Maintenance');
	});
});
