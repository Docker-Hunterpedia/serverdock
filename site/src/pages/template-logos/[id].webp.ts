import { templateLogo, templates } from '../../lib/templates';

export function getStaticPaths() {
	return templates().filter((t) => t.logo).map((t) => ({ params: { id: t.id } }));
}

export function GET({ params }: { params: { id: string } }) {
	return new Response(new Uint8Array(templateLogo(params.id)), { headers: { 'Content-Type': 'image/webp' } });
}
