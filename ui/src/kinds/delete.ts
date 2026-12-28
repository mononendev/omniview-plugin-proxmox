import type { ResourceDeleteTargetV1 } from '@omniviewdev/runtime/ui/pages/v1';

import { RESOURCE_KEYS } from '../constants';
import type { Entry } from '../data/entries';

import type { KindDefinition } from './definition';

// Delete is the host's (`ListPageViewV1.delete`, `DetailPageViewV1.deleteTarget`): it asks, and the backend deletes. Proxmox VE destroys only a stopped guest, and the backend refuses any other with
// "Stop the <guest> before deleting it.". Omniview 0.37 takes no reason of the plugin for a row it is told not to offer Delete, and says of such a row that it is "no longer available for deletion",
// which is not why: so every row of a guest is offered Delete, and the backend's refusal says why. The page's own Delete button can say why before anything is asked.

const NOUNS: ReadonlyMap<string, string> = new Map([
  [RESOURCE_KEYS.virtualMachine, 'virtual machine'],
  [RESOURCE_KEYS.container, 'container'],
]);

/** Which rows of a list the host offers Delete: every guest and snapshot. */
export function listDeletes(kind: Pick<KindDefinition, 'type'>): true | undefined {
  return NOUNS.has(kind.type) || kind.type === RESOURCE_KEYS.snapshot ? true : undefined;
}

/** The Delete of an object's page: what it deletes, or why it cannot be pressed now. None for a type without Delete. */
export function deleteCommandOf(kind: Pick<KindDefinition, 'type' | 'kind' | 'name'>, entry: Entry): { readonly target?: ResourceDeleteTargetV1; readonly disabledReason?: string } | undefined {
  const noun = NOUNS.get(kind.type);
  if (noun === undefined && kind.type !== RESOURCE_KEYS.snapshot) return undefined;
  if (noun !== undefined && entry.data.status !== 'stopped') return { disabledReason: `Stop the ${noun} before deleting it.` };
  const { reference, sourceRevision } = entry.record.record;
  return { target: { reference, name: kind.name(entry), kind: kind.kind, ...(sourceRevision === undefined ? {} : { expectedRevision: sourceRevision }) } };
}
