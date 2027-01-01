/** A field of an unknown value, undefined when the value is no object: a caught error's message, an answer's entry */
export function fieldOf(value: unknown, key: string): unknown {
	return typeof value === 'object' && value !== null ? Reflect.get(value, key) : undefined;
}
