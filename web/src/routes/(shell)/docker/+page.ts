import { redirect } from '@sveltejs/kit';

// /docker is the Containers tab.
export function load({ url }: { url: URL }) {
	// The server asked for goes along.
	redirect(307, `/docker/containers${url.search}`);
}
