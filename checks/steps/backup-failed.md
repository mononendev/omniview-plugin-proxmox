# A backup failed

1. Read the log of the backup task: the guest's or the node's task list. It says why the job or the guest failed. This changes nothing.
2. Common causes:
   - The storage is full or not active: `pvesm status`.
   - The guest is locked by another operation: see its `lock:` line in `qm config <vmid>`.
   - A snapshot named `vzdump` was left by a backup that was cut: `qm listsnapshot <vmid>`.
3. Run the backup again once the cause is gone: `vzdump <vmid> --storage <storage>`, or Run now on the job.
