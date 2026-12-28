# A guest that starts at boot did not start

1. Read why the start failed. These commands change nothing:
   - The node's task list: the task `startall` of the boot (Start all VMs and Containers), and the start task of the guest after it.
   - `qm config <vmid>` or `pct config <vmid>`: are its disks on a storage that is active (`pvesm status`)?
2. Repair the cause, such as a storage that was not active at boot.
3. Start the guest: `qm start <vmid>` or `pct start <vmid>`, or the fix of this finding.
4. A guest that must not start at boot: turn its start at boot off (`qm set <vmid> --onboot 0`).
