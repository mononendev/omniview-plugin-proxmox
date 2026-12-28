# A guest stays locked

1. Make sure that no task holds the lock. These commands change nothing:
   - The guest's task list, and `ps aux | grep -e vzdump -e 'qm ' -e 'pct '` on its node.
   - `qm config <vmid>` or `pct config <vmid>`: the line `lock:` says which operation set it.
2. Finish what the lock was for: a backup that was cut leaves a snapshot named `vzdump` (`qm listsnapshot <vmid>`); a migration that was cut can leave disks on the target node.
3. Remove the lock: `qm unlock <vmid>` or `pct unlock <vmid>`.

**Warning:** unlocking while the task still runs lets a second operation change the guest at the same time, which can damage its disks.
