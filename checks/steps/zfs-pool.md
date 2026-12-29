# A ZFS pool is not healthy

1. Find the disk. These commands change nothing:
   - `zpool status -x <pool>`: the state of each disk of the pool, and the errors.
   - `ls -l /dev/disk/by-id/` to find the serial of the disk that the pool names.
   - `smartctl -a /dev/<disk>`
2. A disk that came back after a short loss (a cable): `zpool clear <pool>`, then `zpool scrub <pool>` and read `zpool status` again when the scrub has ended.
3. A failed disk.

   **Warning:** take the right disk out. Pulling the last good disk of a mirror loses the pool's data.

   Put in a new disk and run `zpool replace <pool> <old disk> <new disk>`. The pool resilvers; it is healthy when `zpool status` says so. For a boot pool, the Proxmox VE documentation (ZFS: Changing a failed bootable device) adds the partitions and the boot loader.
