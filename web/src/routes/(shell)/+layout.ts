import { error, redirect } from '@sveltejs/kit';
import { ApiError, getSession, signedOutReason } from '../../lib/api';
import { setMe } from '../../lib/me.svelte';

// Every shell page needs a session: no session means the Signed-out screen.
export async function load() {
	try {
		const session = await getSession();
		setMe(session);
		return { session };
	} catch (e) {
		if (e instanceof ApiError) {
			if (e.signedOut) redirect(307, `/signed-out?reason=${signedOutReason(e.code)}`);
			error(e.status === 0 ? 503 : e.status, e.message);
		}
		throw e;
	}
}
