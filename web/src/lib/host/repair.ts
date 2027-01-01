// The two repairs of the server (plan 0049 S5), asked for from the menu, the Check page and the Updates tab.
import { runAction } from '../api';
import type { Run } from './HostRun.svelte';
import type { HostCheck } from './jobs';

export const repairServerDock = (found?: HostCheck['repair'], onend?: Run['onend']): Run => ({
	title: 'Repair ServerDock on this server?',
	happens: 'ServerDock compares its files with the signed release and puts back what changed, then restarts.',
	lines: found?.known && found.differs.length ? [`Found different: ${found.differs.map((d) => d.text).join(', ')}.`] : [],
	keeps: 'Your apps, their data and your settings stay.',
	confirm: 'Repair ServerDock',
	code: 'recent',
	doing: 'Repairing ServerDock',
	steps: [{ label: 'Compare the files and put back what changed', go: () => runAction<{ job: number }>('host.repair_serverdock') }],
	done: (j) => (j?.found?.length ? `Put back: ${j.found.map((f) => f.text).join(', ')}.` : 'Every file is as the signed release has it. There was nothing to put back.'),
	onend
});

export const repairPackages = (onend?: Run['onend']): Run => ({
	title: 'Repair the interrupted system update on this server?',
	happens: 'The server finishes the update that stopped part way. A service that is updated restarts; when that is Docker, every app stops for a moment.',
	keeps: 'Your apps, their data and your settings stay.',
	confirm: 'Repair update',
	code: 'recent',
	doing: 'Repairing the interrupted system update',
	steps: [{ label: 'Finish the packages', go: () => runAction<{ job: number }>('host.repair_packages') }],
	done: 'The update is finished and no package is half installed.',
	onend
});
