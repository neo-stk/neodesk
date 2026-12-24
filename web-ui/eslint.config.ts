import js from '@eslint/js';
import svelte from 'eslint-plugin-svelte';
import globals from 'globals';
import ts from 'typescript-eslint';
import namedIconControl from './kit/eslint-rules/named-icon-control.ts';
import noLiteralUiText from './kit/eslint-rules/no-literal-ui-text.ts';
import noRawFormat from './kit/eslint-rules/no-raw-format.ts';

export default ts.config(
	{
		ignores: [
			'build/',
			'.svelte-kit/',
			'node_modules/',
			'test-results/',
			'playwright-report/',
			'static/',
			// The shared UI kit (a submodule): linted in its own repository, neo-stk/ui
			'kit/',
			// Written by vite-plugins/protos.ts, not committed
			'src/lib/remote/client/generated/'
		]
	},
	// A directive that turns off nothing is an error. svelte-kit sync must
	// run before (npm run lint does): without the route types it writes to
	// node_modules/$app, svelte/no-navigation-without-resolve takes every
	// string for a resolved path, finds nothing and calls its directives
	// unused (#513)
	{ linterOptions: { reportUnusedDisableDirectives: 'error' } },
	js.configs.recommended,
	...ts.configs.strict,
	...svelte.configs.recommended,
	{
		languageOptions: { globals: { ...globals.browser, ...globals.node, __ND_DEMO__: 'readonly' } },
		rules: {
			'@typescript-eslint/no-explicit-any': 'error',
			'@typescript-eslint/no-unused-vars': ['error', { argsIgnorePattern: '^_', varsIgnorePattern: '^_' }],
			'no-console': ['error', { allow: ['warn', 'error'] }],
			// Text must be text: no {@html} with outside data. The few static, reviewed
			// strings (inline SVG marks) use the Icon/Logo components, not {@html}.
			'svelte/no-at-html-tags': 'error',
			'svelte/no-target-blank': 'error',
			'svelte/require-each-key': 'error',
			'svelte/valid-compile': 'error',
			// hrefs go through link() in #lib/nav.ts (adds the base); goto/pushState must use resolve()
			'svelte/no-navigation-without-resolve': ['error', { ignoreLinks: true }]
		}
	},
	{
		files: ['**/*.svelte', '**/*.svelte.ts'],
		languageOptions: {
			parserOptions: { projectService: true, extraFileExtensions: ['.svelte'], parser: ts.parser }
		}
	},
	{
		files: ['src/**/*.svelte'],
		plugins: {
			local: { rules: { 'no-literal-ui-text': noLiteralUiText, 'named-icon-control': namedIconControl } }
		},
		rules: { 'local/no-literal-ui-text': 'error', 'local/named-icon-control': 'error' }
	},
	// Dates, times, numbers and sizes for people go through #lib/i18n/format.ts
	// (kit/eslint-rules/no-raw-format.ts says what it reports)
	{
		files: ['src/**/*.ts', 'src/**/*.svelte'],
		plugins: { format: { rules: { 'no-raw-format': noRawFormat } } },
		rules: {
			'format/no-raw-format': [
				'error',
				{
					allow: {
						'src/lib/remote/recording/watermark.ts':
							'the recording watermark has a fixed format on purpose (UTC, ISO), the same for every viewer',
						'src/lib/remote/client/mock-desktops.ts':
							'the mock desktops draw a pretend operating system clock, not console text'
					}
				}
			]
		}
	},
	{
		files: ['tests/**', 'e2e/**'],
		rules: { '@typescript-eslint/no-non-null-assertion': 'off' }
	},
	{
		files: ['scripts/**', '*.config.*'],
		rules: { '@typescript-eslint/no-explicit-any': 'off' }
	}
);
