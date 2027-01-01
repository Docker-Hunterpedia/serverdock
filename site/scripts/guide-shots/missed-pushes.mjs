import { missedPush } from './_helpers.mjs';

export default [
	['missed-pushes-line', '/services/shop/web/builds', missedPush, (p) => [p.getByTestId('newer-commit')]],
];
