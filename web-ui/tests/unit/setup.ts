import '@testing-library/jest-dom/vitest';
import { beforeAll } from 'vitest';

// The shared UI kit reads NeoDesk's data, as the root layout hands it over.
// Loaded in a hook, after the test file's vi.mock calls: kit-host imports the
// session, the API client and the chat client, which tests replace.
beforeAll(async () => {
	const { setupNeoDeskKit } = await import('#lib/kit-host.ts');
	setupNeoDeskKit();
});
