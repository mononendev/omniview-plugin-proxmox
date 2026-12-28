# A replication job of a guest fails

1. Read why. These commands change nothing:
   - `pvesr status`: the jobs, their last sync and their error.
   - `journalctl -u pvescheduler --since -1h`
   - `zfs list -t snapshot | grep <vmid>` on both nodes: the replication snapshots must match.
2. Repair the cause: the target node, the network, or space on the target pool.
3. Run the job now: `pvesr schedule-now <job>`.

**Warning:** deleting the replicated volumes on the target to start again copies the whole disk over the network.
