// Templates (plan 0044, E): the types come from the OpenAPI golden.
import type { components } from './api-types';

type Schemas = components['schemas'];

export type Catalog = Schemas['TemplatesListOutput'];
/** A template as the list has it. */
export type Entry = NonNullable<Catalog['templates'][number]>;
/** The whole of one template, from templates.get. */
export type Template = Schemas['TemplatesGetOutput'];
/** The API's list type allows null entries, which the server never sends. */
export const entries = (c: Catalog | undefined) => (c?.templates ?? []).filter((t): t is Entry => t !== null);
export type InstallInput = Schemas['TemplatesInstallInput'];
export type InstallOutput = Schemas['TemplatesInstallOutput'];
export type TemplateStatus = Schemas['TemplatesStatusOutput'];
export type UpdateCheck = Schemas['TemplatesUpdateCheckOutput'];
export type UpdateOutput = Schemas['TemplatesUpdateOutput'];

export const ACCOUNT_WORDS: Record<string, string> = {
	generated: 'ServerDock makes the password.',
	setup: 'The first visitor makes the account.',
	default_password: 'The app starts with a known password, which ServerDock changes before it can get an address.'
};

/** How far a service is, in words. */
export const deployWords = (x: TemplateStatus['states'][number]) =>
	({ none: 'not deployed yet', queued: 'deploy queued', running: 'deploying', live: 'running', failed: x.live ? 'the last deploy failed; the version before keeps running' : 'the last deploy failed' })[x.deploy] ?? x.deploy;

/** The lines of a note, which a template writes one step per line. */
export const lines = (note: string) => note.split('\n').map((l) => l.trim()).filter(Boolean);

/** A password of 32 characters for a site login, made in the browser. */
export const newPassword = () => btoa(String.fromCharCode(...crypto.getRandomValues(new Uint8Array(24)))).replace(/\+/g, '-').replace(/\//g, '_');

/** What the install said about one service: the queued deploy, or why there is none. */
export const serviceWords = (s: InstallOutput['services'][number]) => (s.note ? `${s.service}: ${s.note}.` : '');
