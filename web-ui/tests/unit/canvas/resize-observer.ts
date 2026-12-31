// jsdom has no layout; the canvas measures its box with bind:clientWidth
globalThis.ResizeObserver ??= class {
	observe() {}
	unobserve() {}
	disconnect() {}
} as unknown as typeof ResizeObserver;
