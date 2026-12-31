// The console is a single-page app: the server only serves the fallback page and the JSON API
export const ssr = false;
export const prerender = false;
// Today's URLs have no trailing slash (/devices, /settings?tab=auth)
export const trailingSlash = 'never';
