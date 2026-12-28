# A disk fails its SMART check

1. Read what the disk says. These commands change nothing:
   - `smartctl -a /dev/<disk>`: reallocated and pending sectors, and the errors it logged.
   - `lsblk -o NAME,SIZE,MODEL,SERIAL,MOUNTPOINT` and the node's Disks panel: what uses the disk (LVM, ZFS, Ceph, a directory).
2. Make sure the data of the disk is somewhere else: a backup, or the other disk of a mirror.
3. Move the data off the disk (migrate guests, move disks to other storage, `zpool replace`, or mark a Ceph OSD out), then replace the disk.

**Warning:** a disk that fails its check can stop at any moment. Do not run a long self-test or a scrub on it before the data is safe: the load can make it fail sooner.
