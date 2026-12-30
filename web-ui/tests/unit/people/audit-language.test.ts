/**
 * The audit log, server events and Hardening tab in the console's language
 * (BUGS L323): the details the server writes most read in German, as do the
 * two Hardening checks and the notes of the built-in groups. The Go source
 * scan in console/wazuh/catalogue checks labels in every locale.
 */
import fs from 'node:fs';
import path from 'node:path';
import { beforeAll, describe, expect, test } from 'vitest';
import { setStrings, t } from '#lib/i18n/i18n.svelte.ts';
import { actionLabel, detailsText, formatDetails, hardeningText } from '../../../src/lib/people/audit.ts';
import { groupNote } from '../../../src/lib/people/users.ts';

const server = path.resolve(__dirname, '../../../../neodesk-server');
const langDir = path.join(server, 'console/static/files/lang');
const read = (code: string) => JSON.parse(fs.readFileSync(path.join(langDir, `${code}.json`), 'utf8'));

describe('in German', () => {
	beforeAll(() => {
		setStrings('de', 'ltr', read('de'));
	});

	test('action chips', () => {
		expect(actionLabel('pairing_code_created', t)).toBe('Kopplungscode erstellt');
		expect(actionLabel('sysinfo_updated', t)).toBe('Systeminformationen aktualisiert');
		expect(actionLabel('enrollment_pending', t)).toBe('Registrierung wartet');
		expect(actionLabel('remote_target_created', t)).toBe('Fernziel erstellt');
		expect(actionLabel('conn_end', t)).toBe('Verbindung beendet');
	});

	test('the details the server writes most', () => {
		expect(detailsText('Created user: kbviewer (viewer)', t)).toBe('Konto kbviewer erstellt (viewer)');
		expect(detailsText('User logged in; ip=10.0.0.5; ua=Firefox/132.0; fingerprint=none', t)).toBe(
			'Angemeldet; Adresse: 10.0.0.5; Browser: Firefox/132.0; Fingerabdruck: none'
		);
		// A browser's user agent holds "; " itself
		expect(
			detailsText(
				'User logged in; ip=10.0.0.5; ua=Mozilla/5.0 (X11; Linux x86_64) Chrome/156.0; fingerprint=none',
				t
			)
		).toBe(
			'Angemeldet; Adresse: 10.0.0.5; Browser: Mozilla/5.0 (X11; Linux x86_64) Chrome/156.0; Fingerabdruck: none'
		);
		// Folder moves name the folder, and the branding reset counts its pictures (#635)
		expect(detailsText('Moved device 900100031 to folder Office', t)).toBe(
			'Gerät 900100031 in den Ordner Office verschoben'
		);
		expect(detailsText('Moved devices out of their folder; devices=2', t)).toBe(
			'Geräte aus ihrem Ordner genommen; Geräte: 2'
		);
		expect(detailsText('Reset branding to defaults; pictures_deleted=1', t)).toBe(
			'Erscheinungsbild auf die Standardwerte zurückgesetzt; Gelöschte Bilder: 1'
		);
		expect(detailsText('Approved enrollment for device 900200005 (mode: standard)', t)).toBe(
			'Registrierung von Gerät 900200005 freigegeben (Modus: standard)'
		);
		expect(detailsText('Device 900100019 tags set to [office, finance]', t)).toBe(
			'Tags von Gerät 900100019 gesetzt auf: office, finance'
		);
		expect(
			detailsText(
				'Unattended session to device 900100018 started; helper=Olga Operator (olga); via=console; relay_session=ab12',
				t
			)
		).toBe(
			'Sitzung ohne Nachfrage zu Gerät 900100018 begonnen; Mitarbeiter: Olga Operator (olga); verbunden über: die Webkonsole; Relay-Sitzung: ab12'
		);
		expect(
			detailsText(
				'Unattended session to device 900100018 refused; helper=olga; reason=outside_schedule; relay_session=ab12',
				t
			)
		).toBe(
			'Sitzung ohne Nachfrage zu Gerät 900100018 abgelehnt; Mitarbeiter: olga; Grund: außerhalb der erlaubten Zeiten; Relay-Sitzung: ab12'
		);
		// A lock the device can't confirm says so, as the device panel does
		expect(
			detailsText(
				'Response action lock_screen on 900100018 ended, result not known; action=lock_screen; status=not_known',
				t
			)
		).toContain('Status: nicht bekannt');
		// Anything else stays as the server wrote it
		expect(detailsText('Language xx deleted', t)).toBe('Language xx deleted');
		expect(detailsText('Moved a; b; c=1', t)).toBe('Moved a; b; c=1');
	});

	test('server event details', () => {
		expect(formatDetails({ reason: 'queued for approval (managed mode)', mode: 'managed' }, t)).toBe(
			'Grund: wartet auf Freigabe (verwalteter Modus), Modus: managed'
		);
		expect(formatDetails({ custom: 'x' }, t)).toBe('custom: x');
	});

	test('the two Hardening checks', () => {
		const timeout = hardeningText(
			{
				id: 'session_timeout',
				name: 'Panel Idle and Absolute Session Timeout',
				description:
					'A console session ends after 30 minutes without a request and 480 minutes after sign-in (SESSION_IDLE_TIMEOUT, SESSION_MAX_AGE).'
			},
			t
		);
		expect(timeout.name).toBe('Leerlauf- und Höchstdauer von Konsolensitzungen');
		expect(timeout.description).toContain('nach 30 Minuten ohne Anfrage und 480 Minuten nach der Anmeldung');
		const single = hardeningText(
			{
				id: 'single_session',
				name: 'Concurrent Panel Session Limit per Account',
				description:
					'A new console login ends the least recently active sessions beyond the limit per account (currently unlimited; Settings, Sign-in, or SESSION_MAX_PER_USER when set) and records IP/User-Agent for audit.'
			},
			t
		);
		expect(single.name).toBe('Grenze für Konsolensitzungen pro Konto');
		expect(single.description).toContain(
			'(derzeit keine Grenze; einzustellen unter Einstellungen, Anmeldung'
		);
	});

	test('notes of the built-in groups', () => {
		expect(groupNote('Default user group', t)).toBe('Standard-Benutzergruppe');
		expect(groupNote('Default group created with organization (commercialization)', t)).toBe(
			'Standardgruppe, mit der Organisation erstellt'
		);
		expect(groupNote('Our own note', t)).toBe('Our own note');
	});
});
