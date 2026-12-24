import { RESOURCE_KEYS } from '../constants';

import { cephClusterKind, cephFilesystemKind, cephManagerKind, cephMetadataServerKind, cephMonitorKind, cephOSDKind, cephPoolKind } from './ceph';
import { containerKind } from './container';
import type { KindDefinition } from './definition';
import { nodeKind } from './node';
import { snapshotKind } from './snapshot';
import { storageKind } from './storage';
import { taskKind } from './task';
import { virtualMachineKind } from './vm';

/** Every type the plugin lists, in the order the sidebar shows them within a category. */
export const KINDS: readonly KindDefinition[] = [
  virtualMachineKind,
  containerKind,
  nodeKind,
  storageKind,
  cephClusterKind,
  cephPoolKind,
  cephOSDKind,
  cephMonitorKind,
  cephManagerKind,
  cephMetadataServerKind,
  cephFilesystemKind,
  taskKind,
  snapshotKind,
];

const BY_TYPE = new Map(KINDS.map((kind) => [kind.type, kind]));

/** The definition of a type, when the plugin has one. */
export const kindOf = (type: string): KindDefinition | undefined => BY_TYPE.get(type);

/** The Ceph types: present in a connection's catalog only when Ceph answered at its start. */
export const CEPH_TYPES: ReadonlySet<string> = new Set(KINDS.filter((kind) => kind.category === 'Ceph').map((kind) => kind.type));

/** The types that have a page of one object where an Open shell or View logs command applies (see `shell.ts`, `logs.ts`). */
export const GUEST_TYPES: ReadonlySet<string> = new Set([RESOURCE_KEYS.virtualMachine, RESOURCE_KEYS.container]);
