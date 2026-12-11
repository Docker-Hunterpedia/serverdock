import { redirect } from '@sveltejs/kit';

// /settings has no page of its own: it opens Security (plan 0020 D3). A fixed internal path.
export function load() {
	redirect(307, '/settings/security');
}
