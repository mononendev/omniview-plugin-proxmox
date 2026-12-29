# A storage is nearly full

1. See what takes the space. These commands change nothing:
   - `pvesm status` and `pvesm list <storage>`: the volumes on the storage.
   - `qm listsnapshot <vmid>` and `pct listsnapshot <vmid>`: old snapshots keep blocks on LVM-thin, ZFS and Ceph.
   - For a backup storage: the backups and the retention of each backup job (`prune-backups`); `pvesm prune-backups <storage> --dry-run` shows what a prune would delete.
2. Free space.

   **Warning:** a deleted volume, snapshot or backup cannot be restored. Check twice that it is the right one.

   Delete what is not needed (old backups with `pvesm prune-backups`, old snapshots, unused disks shown as `unusedN` in a guest's hardware), or move disks to another storage (`qm disk move`).
3. Or grow the storage.
