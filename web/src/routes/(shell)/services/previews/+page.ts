import { redirect } from '@sveltejs/kit';

// The previews of a project are a tab of its page (plan 0051 D3).
export function load({ url }: { url: URL }) {
	const project = url.searchParams.get('project');
	if (project) redirect(307, `/projects/${encodeURIComponent(project)}/previews`);
}
