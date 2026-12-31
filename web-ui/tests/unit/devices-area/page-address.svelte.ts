/** Stands in for $app/state: a page whose address a test can change */
class Page {
	url = $state.raw(new URL('http://localhost/devices/add'));
	state = {};
}
export const page = new Page();
