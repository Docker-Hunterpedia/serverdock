import { redirect } from '@sveltejs/kit';
import { getSession, setupStatus } from '../../../lib/api';

// A fresh install has nobody to sign in: go to setup. Already signed in: go home.
export async function load() {
	let setupRequired = false;
	let passkey = false;
	try {
		const st = await setupStatus();
		setupRequired = st.setup_required;
		passkey = st.passkey_sign_in === true;
	} catch {
		/* the page still works; the sign-in call reports the problem */
	}
	if (setupRequired) redirect(307, '/setup');
	let signedIn = false;
	try {
		await getSession();
		signedIn = true;
	} catch {
		/* not signed in: show the form */
	}
	if (signedIn) redirect(307, '/');
	return { passkey };
}
