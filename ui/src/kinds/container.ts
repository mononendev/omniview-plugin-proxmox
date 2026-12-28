import { RESOURCE_KEYS } from '../constants';

import { stateOfField } from './cells';
import { GUEST_COLUMNS, guestName } from './guest';
import type { KindDefinition } from './definition';

export const containerKind: KindDefinition = {
  type: RESOURCE_KEYS.container,
  page: 'containers',
  detailPage: 'container',
  kind: 'Container',
  nouns: { one: 'Container', other: 'Containers' },
  category: 'Compute',
  tile: { icon: 'box', tone: 'teal' },
  name: guestName,
  state: stateOfField('status'),
  defaultSort: { column: 'vmid', direction: 'ascending' },
  columns: GUEST_COLUMNS,
};
