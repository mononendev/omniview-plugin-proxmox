# Checks

The packs of this directory (`nodes.yaml`, `storage.yaml`, `guests.yaml`, `tasks.yaml`) say what is wrong in a Proxmox VE cluster. Omniview 0.37 runs them on every connection of the plugin and shows their findings in Problems, on Home, on the rows of the plugin's lists, in the Findings section of its pages and on the connection's Summary.

A check reads only facts that the plugin derives in Go (`pkg/plugin/resource/facts.go`) from Proxmox VE's answers: a rule is written once, there. Proxmox VE's objects have no schema, so Omniview 0.37 gives a check no body.

## Cannot tell is not healthy

A fact that the plugin could not read is left out, and a check that reads it cannot tell. A finding that is open stays open; it resolves only when the check says the object is good. The plugin leaves a fact out:

- when the read failed, or Proxmox VE refused it (a token without the right);
- when the token's rights make a list partial: Proxmox VE gives a user without `Sys.Audit` on a node only its own tasks, and lists only the guests that it may see. The plugin reads its token's rights (`GET /access/permissions`) and does not take such a list for the whole;
- for a node that is not online: nothing of it is read.

## From when a check counts

A check that waits counts from when the fault began, as Proxmox VE dates it, never from when the host first saw it. The one exception is said in its finding.

| Check | Counts from |
|---|---|
| `node.offline` | the last report of the node's HA local resource manager (`/cluster/ha/status/current`, which also an idle LRM writes every few seconds); where that cannot be read (no `Sys.Audit` on `/`), when the plugin first saw the node not online, and the finding says so. A start of the plugin starts that time again. |
| `node.no-quorum` | no time: a state |
| `node.memory-overcommitted` | no time: the average of the last 15 minutes |
| `node.certificate-expires` | no wait: the certificate's end |
| `zfs.pool-unhealthy` | no time: a state |
| `disk.smart-failed` | no time: a state |
| `storage.nearly-full` | no time: a state |
| `storage.not-active` | no time: a state |
| `storage.thin-metadata-full` | no time: a state |
| `vm.io-error` | no time: a state |
| `vm.not-started-at-boot`, `container.not-started-at-boot` | the end of the node's `startall` task of its last boot |
| `vm.locked`, `container.locked` | the end of the guest's last task |
| `vm.ha-error`, `container.ha-error` | no time: a state |
| `vm.not-backed-up`, `container.not-backed-up` | no time: a state |
| `vm.backup-failed`, `container.backup-failed` | the end of the backup task |
| `vm.replication-failed`, `container.replication-failed` | the job's last good sync |
| `vm.old-snapshot`, `container.old-snapshot` | no wait: when the snapshot was taken |
| `task.backup-failed` | the end of the task |

A check of virtual machines and one of containers are two checks of one class: Omniview 0.37 targets one type with a check.

## What is no problem

- A node in HA maintenance mode is down on purpose. A node that reboots is back before five minutes.
- A guest that a person paused (`qm suspend`), stopped, or hibernated (lock `suspended`).
- A guest that HA manages is started by HA, not at boot. A guest made after the node's boot was never asked to start at boot. A guest that was started after the failed start at boot, by anybody, is left alone even if it is stopped again.
- A shared storage is one storage: it is told once, on the first node where it is active.
- A failure of one guest in a backup job is told on that guest, not on the job's task as well.
- Rebalancing: a migration holds a lock with a task that runs.
- Subscription and repository state, and nodes of different versions during an upgrade, are not checked.

## What causes what

Omniview draws a cause with the problems it explains under it (host `docs/plugins/checks.md`). Each link is a relation of the plugin's graph, never a wildcard.

- `node.offline` explains `storage.not-active` of the storages attached to the node, and `ha.resource.error` (HA's fence and recovery) of the guests that run on it.
- `storage.nearly-full` explains `guests.paused.io-error` of the virtual machines with a disk on it, `backup.job.failed` of backup tasks that wrote to it, and `backup.guest.failed` of guests whose last backup failed there (the relation `proxmox.backs_up_to`).
- `storage.not-active` explains `guests.onboot.not-running` of guests with a disk on it, and the backup failures the same way.
- `storage.thin-metadata-full` explains `guests.paused.io-error`.
- The checks that explain or are explained give their start as the evidence `since` where Proxmox VE dates it.

## Fixes

- `vm.io-error`: Resume (`resume`). `*.not-started-at-boot`: Start (`start`); its preview says why the start at boot failed. `*.old-snapshot`: Delete the snapshot (`delete-snapshot`, destructive). Each answers a dry run with what it changes and a revision: the guest's identity (`smbios1` uuid, else the `uid` of its config's `meta`), its node, its state and lock, or the snapshot's time. A run is held to that revision: it reads the guest again right before the write and writes nothing when it changed, was replaced, or the snapshot was taken again under its name, and says that nothing was written. Proxmox VE takes no condition with these writes, so a change between that read and the write is not caught.
- None of them can be undone (`rollback: none`), and none may run without a person (`automation: never`).
- Every other fix is manual: the steps in `steps/`, read-only commands first and a warning before a step that can do harm.

## What each check reads, and what it costs

For a cluster of 10 nodes and 500 guests, beside the plugin's 10-second polls of `/cluster/resources` and its per-guest configuration reads (one a minute, which also give `onboot` and the digest):

| Read | Right | When | Requests a minute |
|---|---|---|---|
| `GET /access/permissions` | none | every 10 minutes | 0.1 |
| `GET /cluster/status` | `Sys.Audit` on `/` | every 30 s | 2 |
| `GET /cluster/ha/status/current` | `Sys.Audit` on `/` | every 30 s, only while a node is not online | 0 – 2 |
| `GET /cluster/backup-info/not-backed-up` | `Sys.Audit` on `/` | every 10 minutes | 0.1 |
| `GET /storage` | `Datastore.Audit` | every 10 minutes, with LVM-thin storage | 0.1 |
| `GET /nodes/{node}/disks/lvmthin` | `Sys.Audit` on the node | every 5 minutes, nodes with LVM-thin storage | 2 |
| `GET /nodes/{node}/disks/zfs` | `Sys.Audit` on the node | every 5 minutes | 2 |
| `GET /nodes/{node}/certificates/info` | `Sys.Audit` on the node | every hour | 0.2 |
| `GET /nodes/{node}/disks/list` (runs `smartctl` on every disk) | `Sys.Audit` on the node | at most every 6 hours a node, one node of the cluster in 10 minutes, none in the first 10 minutes | 0.1 |
| `GET /cluster/replication`, then `GET /nodes/{node}/replication` | `Sys.Audit` | every 5 minutes; the nodes only where jobs exist | 0.2 – 2 |
| `GET /nodes/{node}/tasks?typefilter=vzdump` and each backup task's log once | `Sys.Audit` on the node | every 5 minutes; a log once, 5 a list at most | 2 |
| `GET /nodes/{node}/tasks?typefilter=startall` and its log | `Sys.Audit` on the node | once a boot (every 2 minutes until it ended), for nodes with a stopped guest that starts at boot | 0 – 5 |
| a stopped guest's later start, a locked guest's last task | `Sys.Audit` on the node | every 5 and 2 minutes, only such guests | small |
| `GET .../snapshot` of a guest | `VM.Audit` | when its configuration's digest changed, else every 6 hours; 10 a list | 1.4 |
| node memory, average of 15 minutes (`memory` signal, RRD) | `Sys.Audit` on the node | Omniview's metric round, every minute | 10 |
| `GET /cluster/tasks` | `Sys.Audit` | Omniview follows the Task type for `task.backup-failed`: every 10 s | 6 |

The `PVEAuditor` role has every right above.

## Known limits

- `*.backup-failed` reads the backup tasks of the last eight days of the online nodes: a failure older than that, or on a node that is offline now, is not told. A backup log longer than 50,000 lines is read in part. Until every backup log is read (5 a list), the check cannot tell.
- `*.old-snapshot` judges the 64 oldest snapshots of a guest.
- `*.not-started-at-boot` reads the log of the first `startall` task since the node's boot: a start that failed in a later `startall` that a person ran is not told.
- `disk.smart-failed` says nothing of a disk without SMART (a virtual disk, health `UNKNOWN`), and cannot tell for a node in its first ten minutes, or until its turn.
- `node.offline` counts from the plugin's own first sight where the HA status cannot be read; a start of the plugin starts it again.
- The systems broker's data (SMART detail, sensors, services, ZFS from the node) is not used: the broker runs only while a page needs it, and a check would need it all the time.
- Without Proxmox VE 9's cluster identifier (`cluster-id` of `/cluster/status`, which needs `Sys.Audit` on `/`), a connection declares no environment, and its findings are its own: they start again when it reconnects.
