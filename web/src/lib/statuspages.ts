// Status pages (plan 0063, S8): the calls, and what a save or a publish makes public.
import type { components } from './api-types';
import { runAction } from './api';

type Schemas = components['schemas'];
export type Page = Schemas['StatusPagesGetOutput'];
export type Choice = Schemas['StatusPagesListOutput']['checks'][number];
export type Saved = Schemas['StatusPagesSaveOutput'];

export const listPages = (signal?: AbortSignal) => runAction<Schemas['StatusPagesListOutput']>('status_pages.list', {}, signal);
export const getPage = (id: number, signal?: AbortSignal) => runAction<Page>('status_pages.get', { id }, signal);
export const previewPage = (id: number) => runAction<{ html: string }>('status_pages.preview', { id });

export type Row = { check: string; on: boolean; name: string; group: string; show_address: boolean };

/**
 * What these rows make public that `before` did not show: names of new checks and new names, and addresses newly shown.
 * The server works out the same list and refuses a save that does not carry it.
 */
export function newlyPublic(before: Page['checks'], rows: Row[], choices: Choice[]): string[] {
	const out: string[] = [];
	for (const r of rows.filter((r) => r.on)) {
		const old = before?.find((o) => o.check === r.check);
		const name = r.name.trim();
		if (!old || old.name !== name) out.push(name);
		const address = choices.find((c) => c.name === r.check)?.address;
		if (r.show_address && address && (!old || !old.show_address || old.name !== name)) out.push(`${name}: ${address}`);
	}
	return out;
}

export const STAGES = [
	['investigating', 'Investigating'],
	['identified', 'Found the cause'],
	['monitoring', 'Watching the fix'],
	['resolved', 'Resolved']
] as const;

export const stageWord = (stage: string) => STAGES.find(([v]) => v === stage)?.[1] ?? stage;
