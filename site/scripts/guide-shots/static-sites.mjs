import { panel } from './_helpers.mjs';

export default [
	['static-sites-new', '/services/new', (p) => p.getByText('Static site', { exact: true }).click(), panel('Repository and name')],
];
