// Preview only: the update of ServerDock itself.
export const update = $state({ available: true });
/** The version this example server runs, before and after the update. */
export const version = () => (update.available ? '0.2.0' : '0.3.0');
