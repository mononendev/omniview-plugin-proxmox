# Checks

The packs of this directory (`nodes.yaml`, `storage.yaml`, `guests.yaml`, `tasks.yaml`) say what is wrong in a Proxmox VE cluster. Omniview 0.37 runs them on every connection of the plugin and shows their findings in Problems, on Home, on the rows of the plugin's lists, in the Findings section of its pages and on the connection's Summary.

A check reads only facts that the plugin derives in Go (`pkg/plugin/resource/facts.go`) from Proxmox VE's answers: a rule is written once, there. Proxmox VE's objects have no schema, so Omniview 0.37 gives a check no body.

## Cannot tell is not healthy

A fact that the plugin could not read is left out, and a check that reads it cannot tell. A finding that is open stays open; it resolves only when the check says the object is good. The plugin leaves a fact out:

- when the read failed, or Proxmox VE refused it (a token without the right);
- when the token's rights make a list partial: Proxmox VE gives a user without `Sys.Audit` on a node only its own tasks, and lists only the guests that it may see. The plugin asks Proxmox VE for its token's rights on each node's own path (`GET /access/permissions?path=/nodes/{node}`): a right on `/` that does not propagate is no right on the node. It takes the guest list for the whole only when `VM.Audit` propagates from `/vms` and the ACL, which it must be allowed to read, gives the token, its user or any group no role without `VM.Audit` on a guest or a pool (a role of another user takes nothing from the token): `/access/permissions` leaves out a path where the token holds nothing, so a NoAccess cannot be seen there;
- for a node that is not online: nothing of it is read, and of its guests Proxmox VE knows no state and no lock (status `unknown`), so the checks of their state, lock and start at boot cannot tell. An open finding of such a guest stays open;
- for the storages of a node that is not online or booted less than five minutes ago, which Proxmox VE reports as `unknown` until `pvestatd` reports them, and for the quorum of a node that answers and booted less than five minutes ago: it waits for the others;
- for a guest's last backup, while the history of the last eight days is not whole: a node's task list that was cut at 500 tasks, a log cut at 50,000 lines, a log not read yet, or a node that is offline or whose tasks the token does not all see.

## From when a check counts

A check that waits counts from when the fault began, as Proxmox VE dates it, never from when the host first saw it. The one exception is said in its finding.

| Check | Counts from |
|---|---|
| `node.offline` | the last report of the node's HA local resource manager (`/cluster/ha/status/current`, which also an idle LRM writes every few seconds), or the boot of the first node that is online now where that is later, on the nodes' own clock as the reports are: after a shutdown of the whole cluster a node counts from when the cluster came back. Where the HA status cannot be read (no `Sys.Audit` on `/`), from when the plugin saw the node go offline. A node that was offline already when the plugin (or its connection) started went offline before: the check cannot tell until five minutes after that start, and then fires. The finding says which. |
| `node.no-quorum` | no time: a state |
| `node.memory-overcommitted` | no time: the average of the last 15 minutes |
| `node.certificate-expires` | no wait: the certificate's end |
| `zfs.pool-unhealthy` | no time: a state |
| `disk.smart-failed` | no time: a state |
| `storage.nearly-full` | no time: a state |
| `storage.not-active` | no time: a state |
| `storage.thin-metadata-full` | no time: a state |
| `vm.io-error` | no time: a state |
| `vm.not-started-at-boot`, `container.not-started-at-boot` | the end of the node's `startall` task of its last boot: the one that began within 30 minutes plus the node's `startall-onboot-delay` of the boot, on the node's own clock |
| `vm.locked`, `container.locked` | the end of the guest's last task; a guest with no task at all (no time) fires at once |
| `vm.ha-error`, `container.ha-error` | no time: a state |
| `vm.not-backed-up`, `container.not-backed-up` | no time: a state |
| `vm.backup-failed`, `container.backup-failed` | the end of the backup task |
| `vm.replication-failed`, `container.replication-failed` | the job's last good sync |
| `vm.old-snapshot`, `container.old-snapshot` | no wait: when the snapshot was taken |
| `task.backup-failed` | the end of the task |
| `task.backup-warnings` | no wait: the end of the task |

A check of virtual machines and one of containers are two checks of one class: Omniview 0.37 targets one type with a check.

## What is no problem

- A node in HA maintenance mode is down on purpose. A node that reboots is back before five minutes. Its storages are not judged while it is down and for five minutes after its boot.
- A cluster that was shut down and boots: the node that answers first waits for quorum, the others count from when the cluster came back, and the start of the guests is judged once its task has ended.
- A guest that a person paused (`qm suspend`), stopped, or hibernated (lock `suspended`).
- A VMID that is used again: a guest is not judged on the tasks, backups, starts at boot and replication runs from before it was made (the `ctime` of its configuration's `meta`), which were of an earlier guest with its VMID. Its last task is then none.
- A guest that HA manages is started by HA, not at boot. A guest made after the node's boot was never asked to start at boot. A guest that was started after the failed start at boot, by anybody, is left alone even if it is stopped again.
- A shared storage is one storage: it is told once, on the first node where it is active.
- A failure of one guest in a backup job is told on that guest, not on the job's task as well.
- A lock that a task holds while it runs. For most locks that is a task of the guest itself; the others are told apart by the kind of lock:

  | Lock | Tasks that hold it | Where |
  |---|---|---|
  | `backup` | `vzdump` | the guest's node, with the guest's VMID or none (a backup job of several guests runs as one task) |
  | `clone` | `qmclone`, `vzclone` | any node: the clone runs with the VMID of the guest it copies, on that guest's node |
  | `create` | `qmcreate`, `vzcreate`, `qmrestore`, `vzrestore`, `qmclone`, `vzclone` | any node |
  | `migrate` | `qmigrate`, `vzmigrate` | any node, with the guest's VMID: the configuration moves to the target before the task ends on the source |

  The table is `lockWorks` in `pkg/plugin/resource/facts.go`. A lock is judged on a read of the tasks made after the plugin first saw it: a task that took a lock is never missed because the list was read before it began.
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

For a cluster of 10 nodes and 500 guests, beside the plugin's per-guest configuration reads (one a minute, which also give `onboot` and the digest):

| Read | Right | When | Requests a minute |
|---|---|---|---|
| `GET /cluster/resources?type=node`, `storage`, `vm` | `Sys.Audit`, `Datastore.Audit`, `VM.Audit` | every 10 s, once for every kind: the sources of all kinds poll at the same moments and share the read | 18 |
| `GET /access/permissions`, and with `path=/nodes/{node}` for each node | none | every 10 minutes | 1.1 |
| `GET /access/acl`, `GET /access/roles` | `Sys.Audit` on `/access` | every 10 minutes | 0.2 |
| `GET /cluster/status` | `Sys.Audit` on `/` | every 30 s | 2 |
| `GET /cluster/ha/status/current` | `Sys.Audit` on `/` | every 30 s, only while a node is not online | 0 – 2 |
| `GET /cluster/backup`, then `GET /cluster/backup/{id}/included_volumes` of each enabled job | `Sys.Audit` on `/` | every 10 minutes | 0.1 + 0.1 a job |
| `GET /storage` | `Datastore.Audit` | every 10 minutes, with LVM-thin or rbd storage (rbd: the Ceph pool of its link key) | 0.1 |
| `GET /nodes/{node}/disks/lvmthin` | `Sys.Audit` on the node | every 5 minutes, nodes with LVM-thin storage | 2 |
| `GET /nodes/{node}/disks/zfs` | `Sys.Audit` on the node | every 5 minutes | 2 |
| `GET /nodes/{node}/certificates/info` | `Sys.Audit` on the node | every hour | 0.2 |
| `GET /nodes/{node}/disks/list` (runs `smartctl` on every disk) | `Sys.Audit` on the node | at most every 6 hours a node; none in the first 10 minutes after the plugin first connects to the cluster, then one node at a time, spread so that every node is read within some 50 minutes (at least 30 s apart, at most 10 minutes); a reconnect reads nothing again | 0.03 |
| `GET /cluster/replication`, then `GET /nodes/{node}/replication` | `Sys.Audit` | every 5 minutes; the nodes only where jobs exist | 0.2 – 2 |
| `GET /nodes/{node}/tasks?typefilter=vzdump` and each backup task's log once | `Sys.Audit` on the node | every 5 minutes; a log once, newest first, 10 a minute at most | 2 |
| `GET /nodes/{node}/time`, then `GET /nodes/{node}/tasks?typefilter=startall` (only the 30 minutes plus the delay after the boot) and its log; `GET /nodes/{node}/config` for the `startall-onboot-delay` (`Sys.Audit` on `/`; without it the longest, 5 minutes) | `Sys.Audit` on the node | once a boot (every 2 minutes until it ended), for nodes with a stopped guest that starts at boot | 0 – 5 |
| a stopped guest's later start, a locked guest's last task | `Sys.Audit` on the node | every 5 and 2 minutes, only such guests | small |
| `GET /nodes/{node}/tasks?source=active` | `Sys.Audit` on the node | every minute, only while a guest is locked: its own node for a `backup` lock, every online node for `clone`, `create` and `migrate`; again at once when a new lock appears | 0; 1 a node while such a lock is held |
| `GET .../snapshot` of a guest | `VM.Audit` | when its configuration's digest changed, else every 6 hours; 20 a minute at most | 1.4 |
| node memory, average of 15 minutes (`memory` signal, RRD) | `Sys.Audit` on the node | Omniview's metric round, every minute | 10 |
| `GET /cluster/tasks` | `Sys.Audit` | Omniview follows the Task type for `task.backup-failed` and `task.backup-warnings`: every 10 s | 6 |

Beside the checks: Omniview checks the connection every 30 s (`GET /version`, 2 a minute), and a Ceph type that was opened once since the connect (the Summary opens Ceph Status) is read every 10 s until the disconnect, as every followed type: `GET /nodes/{node}/ceph/status` 6 a minute, and as much for each other Ceph type opened (in the app: Pools 6 a minute).

The `PVEAuditor` role has every right above. In all some 50 requests a minute in steady state, 18 of them `/cluster/resources`.

Beside the checks, Omniview lists the types that nobody watches every 2 minutes: the Snapshot type reads a guest's snapshot list only when the guest's configuration changed (its digest) or six hours later, so it costs about what the checks' snapshot reads cost.

Measured on a Proxmox VE 9.3 node with 4 guests, idle for 10 minutes, with the sources of nodes, storage, virtual machines, containers and tasks open and the snapshots listed every 2 minutes, counted in the node's access log for the plugin's own token: 336 requests, 34 a minute. `/cluster/resources` 18 a minute (3 types every 10 s), `/cluster/tasks` 5.8, guest configurations 4 (one a guest a minute), `/cluster/status` 1.7, the snapshot lists 4 in all (each guest once), the backup logs 19 once after the connect, everything else less than 1 a minute. Omniview's metric round (the RRD of each node, about 1 a minute a node) was not part of it. Before this, the same node had 71 a minute in Omniview 0.37.0, counted for an hour.

After a connect the plugin knows nothing yet, and reads what it judges at a bounded rate: at most 20 snapshot lists and 10 backup logs a minute (each a bucket that starts full), so a cluster of 500 guests has every snapshot list after some 25 minutes. The findings come step by step as their facts are read: until then the checks of what is not read cannot tell. A reconnect starts these reads again; the SMART reads do not.

## Known limits

- `*.backup-failed` reads the backup tasks of the last eight days of the online nodes: a failure older than that is not told. While a node is offline or the token does not see all its tasks, no guest's last backup can be told: it may be there. While a task list was cut at 500, or a log was cut at 50,000 lines or is not read yet (10 a minute), a guest whose last backup may be in it cannot be told.
- `*.old-snapshot` judges the 64 oldest snapshots of a guest.
- `*.locked` takes a lock for held while a task of its kind runs (the table above), without asking which guest the task works on: a backup lock that a task left behind is not told while another backup job runs on the node, nor a clone lock while another clone runs in the cluster. It is told when they end.
- `*.not-backed-up` counts only the enabled backup jobs (their `included_volumes`), where Proxmox VE's own list (`/cluster/backup-info/not-backed-up`) counts a disabled job too.
- `node.memory-overcommitted`: a token that may not see every guest sums only those it sees, which says something only when they already have more memory than the node; else the check cannot tell.
- `*.not-started-at-boot` reads the log of the `startall` task that began within 30 minutes plus the node's `startall-onboot-delay` of the node's boot: a start that failed in a later `startall` that a person ran is not told. The boot time is the node's own clock less its uptime, read once a boot, so a client whose clock is off does not miss the task. A node keeps some 2,000 tasks in its index: on a busy node that has been up for weeks the boot's task is gone, and from then on a stopped guest set to start at boot cannot be told (the Summary then says that not all was checked). When that task stopped early (it lost quorum), a stopped guest set to start at boot that it did not reach is told with the task's error; one made after the task (the `ctime` of its configuration's `meta`) is not. A guest without `ctime` (made before Proxmox VE 8) counts as made before.
- `disk.smart-failed` says nothing of a disk without SMART (a virtual disk, health `UNKNOWN`), and cannot tell for a node until its turn: within about an hour of the plugin's first connect to the cluster (longer for a cluster of more than 100 nodes, at 30 s a node).
- `node.offline` counts from the plugin's own sight where the HA status cannot be read; a node that was offline when the plugin started cannot be told for five minutes.
- At connect only Proxmox VE's own answers about Ceph decide: a node that says Ceph is not installed or not set up has none, any other answer is a Ceph that is lost. A node that could not be asked (a timeout, pveproxy's 595) says nothing; when no node could be asked, the plugin offers the Ceph types, and their reads say what is there.
- A token that may not read Ceph (`ceph/status` answers 403) cannot tell whether the cluster runs Ceph: the plugin connects and offers the Ceph types, which say that they cannot be read, also on a cluster without Ceph. No check of this plugin reads them, so they leave nothing "not checked".
- A fix or action whose Proxmox VE task ran and ended with an error is shown by Omniview 0.37 as of an unknown outcome: the task may have done a part (a destroy, a migration, a clone), and 0.37 has no class for "failed after doing a part" of an action. The plugin's words say the task's error and that what it did stays.
- The systems broker's data (SMART detail, sensors, services, ZFS from the node) is not used: the broker runs only while a page needs it, and a check would need it all the time.
- Without Proxmox VE 9's cluster identifier (`cluster-id` of `/cluster/status`, which needs `Sys.Audit` on `/`), a connection declares no environment, and its findings are its own: they start again when it reconnects.
