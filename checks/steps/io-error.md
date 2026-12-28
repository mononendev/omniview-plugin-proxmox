# A virtual machine is paused by an I/O error

1. Find which disk failed and why. These commands change nothing:
   - `qm status <vmid> --verbose`: the status io-error.
   - `qm config <vmid>`: the storage of each disk.
   - `pvesm status`: is a storage full or not active?
   - `journalctl --since -1h | grep -i -e 'i/o error' -e 'no space'`
2. Remove the cause: free space on the storage, or bring it back.
3. Resume the virtual machine.

   **Warning:** resuming before the cause is gone pauses it again at once. Do not stop it to get it going: writes that were held are then lost.

   `qm resume <vmid>`, or the fix of this finding.
