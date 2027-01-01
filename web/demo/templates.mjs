// The templates of the local demo. The public demo's build writes the real list of the repository over this file
// (demo/catalog.mjs), with the logos beside it.
/** @type {any[]} */
export const TEMPLATES = [
	['uptime-kuma', 'Uptime Kuma', 'Monitoring', 'Watches your sites and says when one stops answering.', '2.0', 256],
	['ghost', 'Ghost', 'Publishing', 'A blog and newsletter.', '5.2', 512],
	['vaultwarden', 'Vaultwarden', 'Security', 'A password manager for your team.', '1.33', 256],
	['postgres', 'PostgreSQL', 'Databases', 'A PostgreSQL database.', '17', 256]
].map(([id, name, category, summary, app_version, memory_mb]) => ({ id, name, category, summary, app_version, version: '1', origin: 'serverdock', logo: false, needs: { https: false, memory_mb } }));
