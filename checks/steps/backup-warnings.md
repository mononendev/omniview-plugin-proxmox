# A backup ended with warnings

1. Read the log of the backup task: the node's task list. Its `WARN:` lines say what went wrong. This changes nothing.
2. A common cause: the guest agent could not freeze the file systems (`fs-freeze`). The backup is crash-consistent only. See whether the agent runs in the guest: `qm agent <vmid> ping`.
3. Once the cause is gone, the next run of the job that ends well ends this note.
