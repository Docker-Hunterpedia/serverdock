import { main, button } from './_helpers.mjs';

export default [
	// The canvas fills the window, so the window is made as high as the picture and the cards are fitted to it.
	['project-page-canvas', '/projects/shop', async (p) => (await p.setViewportSize({ width: 1100, height: 900 }), await p.waitForTimeout(400), await p.getByRole('button', { name: 'Fit to screen' }).click()), main, 900],
	['project-page-grid', '/projects/shop/grid', null, main, 1048],
];
