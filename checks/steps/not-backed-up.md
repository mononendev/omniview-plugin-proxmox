# No backup job covers a guest

1. See the jobs. This changes nothing: Datacenter › Backup, or `pvesh get /cluster/backup`.
2. Add the guest to a job, or make a job for it. A job that backs up all guests (`--all`) covers new guests too.
3. A guest that needs no backup: turn this check off for it, or keep it as a note.
