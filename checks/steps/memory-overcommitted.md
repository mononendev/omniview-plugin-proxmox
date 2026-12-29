# A node's memory is overcommitted and full

1. See what uses the memory. These commands change nothing:
   - `free -h` and `cat /proc/pressure/memory` on the node.
   - `qm list` and `pct list`, and the memory of each running guest in the node's summary.
   - `arc_summary | head -40` where the node uses ZFS: its cache (ARC) can take a large share of the memory.
2. Give the node room.

   **Warning:** lowering the memory of a running guest, or of one that uses it, can make its own system kill processes.

   Migrate a guest to a node with free memory, or lower the memory of guests that do not use what they have.
3. To limit the ZFS cache, set `options zfs zfs_arc_max=<bytes>` in `/etc/modprobe.d/zfs.conf`, run `update-initramfs -u`, and reboot the node when it suits.
