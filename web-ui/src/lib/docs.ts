/** A page on docs.neode.sk, in German for a German console and in English
 *  otherwise. `path` has no leading slash, e.g. "console/add-a-computer". */
export function docsHref(path: string, lang: string): string {
	return `https://docs.neode.sk${lang === 'de' ? '/de' : ''}/${path}`;
}
