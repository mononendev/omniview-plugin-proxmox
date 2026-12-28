import { RESOURCE_KEYS } from '../constants';
import { monitorCount } from '../utils/cephStatus';
import { fieldValue, numberOf, type NativeObject } from '../utils/format';

import { boolCell, bytesCell, countCell, none, RATIO_COLUMN_WIDTH, ratioCell, stateOfField, statusCell, textCell } from './cells';
import type { Entry } from '../data/entries';
import type { KindColumn, KindDefinition } from './definition';

const text = (id: string, header: string, field: string, options: { fit?: KindColumn['fit']; width?: number; mono?: boolean } = {}): KindColumn => ({
  id,
  header,
  fit: options.fit ?? 'flex',
  ...(options.width === undefined ? {} : { width: options.width }),
  cell: (entry) => textCell(entry.data, field, options.mono),
  sort: 'text',
  sortValue: (entry) => String(fieldValue(entry.data, field) ?? ''),
});
const status = (id: string, header: string, field: string): KindColumn => ({
  id,
  header,
  fit: 'fixed',
  width: 130,
  cell: (entry) => statusCell(entry.data, field),
  sort: 'text',
  sortValue: (entry) => String(fieldValue(entry.data, field) ?? ''),
});
const bytes = (id: string, header: string, field: string): KindColumn => ({
  id,
  header,
  fit: 'fixed',
  width: 100,
  align: 'end',
  cell: (entry) => bytesCell(entry.data, field),
  sort: 'number',
  sortValue: (entry) => numberOf(fieldValue(entry.data, field)),
});
const count = (id: string, header: string, field: string, width = 80): KindColumn => ({
  id,
  header,
  fit: 'fixed',
  width,
  align: 'end',
  cell: (entry) => countCell(entry.data, field),
  sort: 'number',
  sortValue: (entry) => numberOf(fieldValue(entry.data, field)),
});
const version = text('version', 'Version', 'ceph_version_short', { fit: 'fixed', width: 110 });

const named = (field: string) => (entry: Entry): string => String(fieldValue(entry.data, field) ?? entry.id);

export const cephClusterKind: KindDefinition = {
  type: RESOURCE_KEYS.cephCluster,
  page: 'ceph-cluster',
  detailPage: 'ceph-cluster-entry',
  kind: 'Ceph cluster',
  nouns: { one: 'Ceph cluster', other: 'Ceph clusters' },
  category: 'Ceph',
  tile: { icon: 'heart-pulse', tone: 'red' },
  name: named('fsid'),
  state: stateOfField('health.status'),
  defaultSort: { column: 'fsid', direction: 'ascending' },
  columns: [
    text('fsid', 'FSID', 'fsid', { fit: 'id', mono: true }),
    status('health', 'Health', 'health.status'),
    {
      id: 'monitors',
      header: 'Monitors',
      fit: 'fixed',
      width: 90,
      align: 'end',
      cell: (entry) => {
        const total = monitorCount(entry.data as NativeObject);
        return total === undefined ? none() : { kind: 'number', value: total };
      },
      sort: 'number',
      sortValue: (entry) => monitorCount(entry.data as NativeObject),
    },
    count('osds', 'OSDs', 'osdmap.num_osds'),
    count('osdsUp', 'OSDs up', 'osdmap.num_up_osds'),
    count('osdsIn', 'OSDs in', 'osdmap.num_in_osds'),
    count('pools', 'Pools', 'pgmap.num_pools'),
    count('pgs', 'PGs', 'pgmap.num_pgs'),
    bytes('used', 'Used', 'pgmap.bytes_used'),
    bytes('size', 'Size', 'pgmap.bytes_total'),
  ],
};

export const cephPoolKind: KindDefinition = {
  type: RESOURCE_KEYS.cephPool,
  page: 'ceph-pools',
  detailPage: 'ceph-pool',
  kind: 'Ceph pool',
  nouns: { one: 'Pool', other: 'Pools' },
  category: 'Ceph',
  tile: { icon: 'boxes', tone: 'red' },
  name: named('pool_name'),
  defaultSort: { column: 'pool', direction: 'ascending' },
  columns: [
    text('pool', 'Pool', 'pool_name', { fit: 'id' }),
    text('type', 'Type', 'type', { fit: 'fixed', width: 110 }),
    count('size', 'Size', 'size'),
    count('minSize', 'Min size', 'min_size'),
    count('pgNum', 'PGs', 'pg_num'),
    text('autoscale', 'Autoscale', 'pg_autoscale_mode', { fit: 'fixed', width: 100 }),
    text('crush', 'CRUSH rule', 'crush_rule_name'),
    bytes('used', 'Used', 'bytes_used'),
    {
      id: 'percentUsed',
      header: 'Used %',
      fit: 'fixed',
      width: RATIO_COLUMN_WIDTH,
      cell: (entry) => ratioCell(numberOf(entry.data.percent_used), 'Pool used'),
      sort: 'number',
      sortValue: (entry) => numberOf(entry.data.percent_used),
    },
  ],
};

export const cephOSDKind: KindDefinition = {
  type: RESOURCE_KEYS.cephOSD,
  page: 'ceph-osds',
  detailPage: 'ceph-osd',
  kind: 'Ceph OSD',
  nouns: { one: 'OSD', other: 'OSDs' },
  category: 'Ceph',
  tile: { icon: 'database', tone: 'red' },
  name: named('name'),
  state: stateOfField('status'),
  defaultSort: { column: 'name', direction: 'ascending' },
  columns: [
    text('name', 'OSD', 'name', { fit: 'id' }),
    text('host', 'Host', 'host', { fit: 'fixed', width: 120 }),
    status('status', 'Status', 'status'),
    { id: 'in', header: 'In', fit: 'fixed', width: 70, cell: (entry) => boolCell(entry.data, 'in'), sort: 'number', sortValue: (entry) => (entry.data.in === 1 || entry.data.in === true ? 1 : 0) },
    text('class', 'Class', 'device_class', { fit: 'fixed', width: 80 }),
    count('weight', 'Weight', 'crush_weight'),
    bytes('used', 'Used', 'bytes_used'),
    bytes('size', 'Size', 'total_space'),
    count('latency', 'Latency (ms)', 'apply_latency_ms', 110),
    version,
  ],
};

export const cephMonitorKind: KindDefinition = {
  type: RESOURCE_KEYS.cephMonitor,
  page: 'ceph-monitors',
  detailPage: 'ceph-monitor',
  kind: 'Ceph monitor',
  nouns: { one: 'Monitor', other: 'Monitors' },
  category: 'Ceph',
  tile: { icon: 'radar', tone: 'red' },
  name: named('name'),
  state: stateOfField('state'),
  defaultSort: { column: 'name', direction: 'ascending' },
  columns: [
    text('name', 'Monitor', 'name', { fit: 'id' }),
    text('host', 'Host', 'host', { fit: 'fixed', width: 120 }),
    status('state', 'State', 'state'),
    { id: 'quorum', header: 'Quorum', fit: 'fixed', width: 80, cell: (entry) => boolCell(entry.data, 'quorum'), sort: 'number', sortValue: (entry) => (entry.data.quorum === 1 || entry.data.quorum === true ? 1 : 0) },
    text('addr', 'Address', 'addr', { mono: true }),
    version,
  ],
};

export const cephManagerKind: KindDefinition = {
  type: RESOURCE_KEYS.cephManager,
  page: 'ceph-managers',
  detailPage: 'ceph-manager',
  kind: 'Ceph manager',
  nouns: { one: 'Manager', other: 'Managers' },
  category: 'Ceph',
  tile: { icon: 'gauge', tone: 'red' },
  name: named('name'),
  state: stateOfField('state'),
  defaultSort: { column: 'name', direction: 'ascending' },
  columns: [text('name', 'Manager', 'name', { fit: 'id' }), text('host', 'Host', 'host', { fit: 'fixed', width: 120 }), status('state', 'State', 'state'), text('addr', 'Address', 'addr', { mono: true }), version],
};

export const cephMetadataServerKind: KindDefinition = {
  type: RESOURCE_KEYS.cephMetadataServer,
  page: 'ceph-mds',
  detailPage: 'ceph-mds-entry',
  kind: 'Ceph metadata server',
  nouns: { one: 'Metadata server', other: 'Metadata servers' },
  category: 'Ceph',
  tile: { icon: 'folder', tone: 'red' },
  name: named('name'),
  state: stateOfField('state'),
  defaultSort: { column: 'name', direction: 'ascending' },
  columns: [
    text('name', 'MDS', 'name', { fit: 'id' }),
    text('host', 'Host', 'host', { fit: 'fixed', width: 120 }),
    status('state', 'State', 'state'),
    text('fs', 'File system', 'fs_name', { fit: 'fixed', width: 120 }),
    count('rank', 'Rank', 'rank'),
    text('addr', 'Address', 'addr', { mono: true }),
    version,
  ],
};

export const cephFilesystemKind: KindDefinition = {
  type: RESOURCE_KEYS.cephFilesystem,
  page: 'ceph-filesystems',
  detailPage: 'ceph-filesystem',
  kind: 'Ceph file system',
  nouns: { one: 'File system', other: 'File systems' },
  category: 'Ceph',
  tile: { icon: 'folder-tree', tone: 'red' },
  name: named('name'),
  defaultSort: { column: 'name', direction: 'ascending' },
  columns: [text('name', 'File system', 'name', { fit: 'id' }), text('metadata', 'Metadata pool', 'metadata_pool'), text('data', 'Data pools', 'data_pools')],
};
