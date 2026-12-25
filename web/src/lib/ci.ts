// Plan 0045 F: types of "Build in GitHub Actions" (image_hooks.*, ci.workflow).
import type { components } from './api-types';

type Schemas = components['schemas'];

export type ImageHook = Schemas['ImageHooksGetOutput'];
export type ImageHookCreated = Schemas['ImageHooksCreateOutput'];
export type Workflow = Schemas['CiWorkflowOutput'];
