import { render, screen } from '@testing-library/svelte';
import { describe, expect, test } from 'vitest';
import ConnectionDiagram from '#lib/devices-area/ConnectionDiagram.svelte';

describe('ConnectionDiagram', () => {
	const props = {
		idServer: 'remote.example.com',
		relay: 'relay.example.com',
		idPort: 21116,
		relayPort: 21117
	};

	test('direct first: the steps say direct, otherwise relay, and the direct path is drawn', () => {
		render(ConnectionDiagram, { ...props, mode: 'direct-first' });
		const steps = screen.getAllByRole('listitem').map((li) => li.textContent);
		expect(steps).toEqual([
			'Both computers keep in touch with the ID server (remote.example.com:21116). When you connect, it tells each side where the other is.',
			'If the networks allow it, the two computers then talk to each other directly.',
			'Otherwise the session goes through the relay server (relay.example.com:21117).'
		]);
		expect(document.querySelectorAll('.dg-edge.is-direct')).toHaveLength(1);
		expect(document.querySelector('.dg-edge.is-off')).toBeNull();
		const img = screen.getByRole('img');
		expect(img.getAttribute('aria-labelledby')).toBe(document.querySelector('figcaption')!.id);
	});

	test('relay only: the steps say direct is off and every session uses the relay', () => {
		render(ConnectionDiagram, { ...props, mode: 'relay-only' });
		const steps = screen.getAllByRole('listitem').map((li) => li.textContent);
		expect(steps).toEqual([
			'Both computers keep in touch with the ID server (remote.example.com:21116). When you connect, it tells each side where the other is.',
			'A direct connection is switched off on this server.',
			'Every session goes through the relay server (relay.example.com:21117).'
		]);
		expect(document.querySelectorAll('.dg-edge.is-off')).toHaveLength(1);
		expect(document.querySelector('.dg-edge.is-direct')).toBeNull();
		expect(document.querySelector('.dg-label.is-off')?.textContent).toBe('2 (off)');
	});

	test('the relay falls back to the ID server host, and each diagram has its own marker ids', () => {
		render(ConnectionDiagram, { idServer: 'id.example.com' });
		render(ConnectionDiagram, { idServer: 'id.example.com' });
		expect(screen.getAllByText(/relay server \(id\.example\.com:21117\)/)).toHaveLength(2);
		const ids = [...document.querySelectorAll('marker')].map((m) => m.id);
		expect(new Set(ids).size).toBe(4);
	});
});
