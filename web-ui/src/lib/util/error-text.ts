/** The message of a caught error, else the fallback; a 403 already reads as a sentence */
export function errorText(err: unknown, fallback: string): string {
	return err instanceof Error && err.message ? err.message : fallback;
}
