import { redirect } from '@sveltejs/kit';

// /docker is the Containers tab.
export function load() {
	redirect(307, '/docker/containers');
}
