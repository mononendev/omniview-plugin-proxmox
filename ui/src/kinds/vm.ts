import { RESOURCE_KEYS } from '../constants';

import { stateOfField } from './cells';
import { GUEST_COLUMNS, guestName } from './guest';
import type { KindDefinition } from './definition';

export const virtualMachineKind: KindDefinition = {
  type: RESOURCE_KEYS.virtualMachine,
  page: 'virtual-machines',
  detailPage: 'virtual-machine',
  kind: 'Virtual machine',
  nouns: { one: 'Virtual machine', other: 'Virtual machines' },
  category: 'Compute',
  tile: { icon: 'layers', tone: 'purple' },
  name: guestName,
  state: stateOfField('status'),
  defaultSort: { column: 'vmid', direction: 'ascending' },
  columns: GUEST_COLUMNS,
};
