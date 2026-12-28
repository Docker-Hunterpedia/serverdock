// Preview only: which dialog of the project pages is open.
export type Spec = { kind: 'logs' | 'terminal' | 'service-vars' | 'service-networks' | 'website' | 'stop' | 'delete' | 'create'; name: string };

class Ui {
	spec = $state<Spec | null>(null);
	/** Counted so that the same dialog can be asked for twice. */
	asked = $state(0);
	show(spec: Spec) {
		this.spec = spec;
		this.asked++;
	}
}
export const ui = new Ui();
