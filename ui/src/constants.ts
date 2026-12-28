export const PLUGIN_ID = 'proxmox';

/** The provider of the plugin's resource types, as the catalog says it (`typeVisualKey(PROVIDER, type)`). */
export const PROVIDER = 'proxmox';

export const RESOURCE_KEYS = {
  node: 'proxmox::v1::Node',
  storage: 'proxmox::v1::Storage',
  virtualMachine: 'proxmox::v1::VirtualMachine',
  container: 'proxmox::v1::Container',
  task: 'proxmox::v1::Task',
  snapshot: 'proxmox::v1::Snapshot',
  cephCluster: 'proxmox::v1::CephCluster',
  cephPool: 'proxmox::v1::CephPool',
  cephOSD: 'proxmox::v1::CephOSD',
  cephMonitor: 'proxmox::v1::CephMonitor',
  cephManager: 'proxmox::v1::CephManager',
  cephMetadataServer: 'proxmox::v1::CephMetadataServer',
  cephFilesystem: 'proxmox::v1::CephFilesystem',
} as const;

/** Usage meter colours by percent: green to 60, amber to 85, red above. */
export const USAGE_ZONES = { low: 60, high: 85 } as const;

/** Ceph capacity meter colours: green to 75, amber to Ceph's default nearfull ratio (85), red above. */
export const CEPH_USAGE_ZONES = { low: 75, high: 85 } as const;
