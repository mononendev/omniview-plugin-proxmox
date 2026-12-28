# A replication job of a guest fails

**Warning:** do not delete the replicated volumes on the target to start the job again from scratch: that copies the whole disk over the network, and until it ends a failover to the target has no copy.

1. Read why. These commands change nothing:
   - `pvesr status`: the jobs, their last sync and their error.
   - `journalctl -u pvescheduler --since -1h`
   - `zfs list -t snapshot | grep <vmid>` on both nodes: the replication snapshots must match.
2. Repair the cause: the target node, the network, or space on the target pool.
3. Run the job now: `pvesr schedule-now <job>`.
