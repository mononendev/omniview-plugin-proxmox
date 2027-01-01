# Omniview Proxmox VE plugin

Browse and operate Proxmox VE clusters in Omniview: nodes, storage, QEMU virtual machines, LXC
containers and the cluster's Ceph (status, pools, OSDs, monitors, managers, metadata servers,
CephFS). Guests can be started, shut down, stopped, rebooted, edited and destroyed; nodes and guests
have metrics and shells; nodes and Ceph daemons have logs. See [Operations](#operations).

Requires Omniview 0.37.0 or later (the first host that reads `extensions.v2.json` and the new UI). It is built on plugin-sdk v0.86.0 and `@omniviewdev/kit`, `@omniviewdev/runtime` and `@omniviewdev/vite-plugin` 0.37.0; upgrade the host and plugin together. What moved since 0.3 is listed in [MIGRATING.md](MIGRATING.md).

## Setup

The plugin talks to the Proxmox VE API with an API token. One API endpoint serves the whole
cluster: `/cluster/resources` on any node lists every node, guest and storage, and Ceph requests are
forwarded to a node that runs Ceph. `PVEAuditor` covers browsing, Ceph and metrics; the
[operations](#operations) need more.

### 1. Create a read-only token

On any cluster node, as root:

```sh
pveum user add omniview@pve --comment "Omniview read-only"
pveum acl modify / --users omniview@pve --roles PVEAuditor
pveum user token add omniview@pve omniview --privsep 0 --comment "Omniview plugin"
```

The last command prints the token secret (`value`) once; copy it. `--privsep 0` gives the token
the user's `PVEAuditor` rights. With privilege separation on, the token needs its own ACL:
`pveum acl modify / --tokens 'omniview@pve!omniview' --roles PVEAuditor`.

### 2. Pick a URL the certificate covers

The plugin verifies TLS. The host in `url` must be a name or IP in the node's certificate:

```sh
echo | openssl s_client -connect NODE:8006 2>/dev/null | openssl x509 -noout -issuer -ext subjectAltName
```

| Certificate | Config |
| --- | --- |
| Publicly trusted (ACME / Let's Encrypt, e.g. a Tailscale `*.ts.net` cert) | `url` with a name from the certificate; no `ca_file` |
| Proxmox default, issued by the cluster CA | `ca_file` pointing at a copy of `/etc/pve/pve-root-ca.pem` |
| Neither works | `insecure_skip_verify: true` (last resort; disables verification) |

### 3. Write the config file

Each entry under `clusters:` becomes one connection. The default file is
`~/.config/omniview-proxmox/clusters.yaml` on the machine running Omniview; list more files under
the plugin's **Cluster config files** setting. A listed file that does not exist is skipped.

```sh
mkdir -p ~/.config/omniview-proxmox && chmod 700 ~/.config/omniview-proxmox
touch ~/.config/omniview-proxmox/clusters.yaml && chmod 600 ~/.config/omniview-proxmox/clusters.yaml
```

```yaml
clusters:
  - id: homelab                     # stable connection ID, unique across all files
    name: Homelab                   # optional display name, defaults to id
    url: https://pve1.example.ts.net:8006   # server root, no /api2/json
    token_id: omniview@pve!omniview
    token_secret: 00000000-0000-0000-0000-000000000000
    # ca_file: ~/.config/omniview-proxmox/homelab-ca.pem   # copy of /etc/pve/pve-root-ca.pem
    # insecure_skip_verify: true
    # console_user: omniview@pve                # optional, for shells; see below
    # console_password_file: ~/.config/omniview-proxmox/homelab-console.pw
    # ssh:                                      # optional, SSH shells; see "SSH shells" below
    #   user: root
```

Unknown keys, duplicate IDs and a `url` with a path are rejected. The token secret is read from the
file each time a connection starts and is never sent to the UI.

Shells (node shell, container console, VM serial console) need a user login: Proxmox VE consoles
reject API tokens ([bug 6079](https://bugzilla.proxmox.com/show_bug.cgi?id=6079)). To enable them,
set `console_user` (`USER@REALM`, not a token) and exactly one of `console_password` or
`console_password_file` (a file holding the password; surrounding whitespace is trimmed). Each shell
logs that user in with `POST /access/ticket`; the password is never sent to the UI or logged. The
user needs `Sys.Console` on `/nodes/{node}` for node shells and `VM.Console` on the guest for
consoles, and must not have two-factor authentication. Node shells run as that user, so any user
other than `root@pam` gets a login prompt. VM consoles use the serial port
(`qm set <vmid> -serial0 socket`).

The endpoint is a single node: if it is down, the connection fails even when the rest of the
cluster is up. For a fallback, add a second entry with its own `id` and another node's `url`.

#### SSH shells

With an `ssh` section, node and container shells can also open over SSH: a node's login shell, and
`pct enter <vmid>` on the container's node for a container. Without the section the plugin opens no
SSH connection. Every SSH setting of a cluster lives in this one section. Its keys, their meaning
and its strict parser are the package `pkg/sshsection` of the systems-broker module, with the examples
every reader must accept and refuse; the connections and host-key approval are its `pkg/sshaccess`
(see its `docs/ssh-access.md`). Unknown keys, invalid values and an `ssh:` without a value are
rejected with the line they are on. Such an error belongs to its cluster alone: that cluster does not
connect and says why, and the other clusters of the file load. A version of this plugin from before
the section refuses a file that has one and loads none of its clusters: update the plugin before you
add the section.

```yaml
    ssh:
      user: root                    # required: there is no default account
      port: 22                      # default 22
      agent: true                   # use the keys of the SSH agent at SSH_AUTH_SOCK (default true)
      identity_files: [~/.ssh/pve_ed25519]   # default: OpenSSH's (~/.ssh/id_ed25519 and the others); [] for none
      ssh_config: ~/.ssh/config     # where aliases and jump hosts are looked up; default ~/.ssh/config and the system file; a path set here must exist
      known_hosts_files:            # default: OpenSSH's (~/.ssh/known_hosts and the system file)
        - ~/.config/omniview-proxmox/known_hosts
        - ~/.ssh/known_hosts
      host_keys:                    # optional pins: only these keys are accepted for that host; names compare in lower case, without a trailing dot
        pve1: ["ssh-ed25519 AAAA… root@pve1"]   # the content of /etc/ssh/ssh_host_ed25519_key.pub; an alias node is pinned by its node name
        bastion.example.org: ["ssh-ed25519 AAAA…"]   # a jump host, named as in a jump list below (host only); other names are refused
      shell: ssh                    # what the Shell button opens on nodes and containers: ssh (default) or termproxy
      nodes:                        # optional, by Proxmox VE node name
        pve1: {address: 192.0.2.11, port: 22, user: admin}
        pve2: {alias: pve2-admin}   # a Host of ssh_config: its HostName, Port, IdentityFile, UserKnownHostsFile, ProxyJump
        pve3: {jump: [bastion.example.org:2222]}   # jump hosts in order, [user@]host[:port] or ssh_config Hosts, at most four
```

The node's address comes from the first of these that has one, and the host-key dialog shows which:
`alias` (the ssh_config `HostName`), `address`, the node's `ip` in `GET /cluster/status` (its cluster
network address, which needs `Sys.Audit` on `/`; the dialog says when the token lacks it), the host
of `url` for the node that answers the API, and last, only when `/cluster/status` cannot be read,
the node name itself, resolved by this computer and not verified. A node that `/cluster/status` does
not list is refused unless `address` or `alias` names it. An address that comes from
`/cluster/status`, from the host of `url` or from the node name is never dialled when it is an
address of this computer (a loopback address, one of its interfaces, the end of a tunnel to the API):
the connection is not opened, and the error names the address. This computer's own SSH server must
not answer as a node. An `address` that you write is your own and is not checked, and neither is a
node behind a jump host, which resolves and dials the address itself. For an alias node the section still wins
where it sets something, as options given to `ssh` do: the account is always `user` (the node's, else
the section's), and `port`, `identity_files`, `known_hosts_files` and `agent: false` replace the
alias's values when set. `agent`, `identity_files`, `known_hosts_files` and `host_keys` govern the
jump hosts too, over what ssh_config says for them; a jump host's account and port come from its
jump reference or ssh_config.

Keys come from the agent and from `identity_files`, which are offered first, then the agent's other
keys. sshd ends a login after a few refused keys (`MaxAuthTries`, 6 by default); when the agent holds
many keys, list the node's key under `identity_files` or set `agent: false`; the error says how many
keys the agent offers. An `identity_files` entry or `ssh_config` that does not exist is an error, as
is an agent that `SSH_AUTH_SOCK` names and that does not answer. The plugin never asks for a passphrase: a terminal
tab is not a safe place to type one, because other Omniview windows receive the terminal's events.
Load an encrypted key into the agent (`ssh-add`) instead; a shell that needs one says so. A password
or keyboard-interactive login is refused the same way.

Host keys, of nodes and jump hosts, are checked against `known_hosts_files`. A host whose key is not
there yet is refused with **Host key not approved**. Open the node's page, choose **SSH host key…**
from its menu, compare the fingerprint shown with the one the host prints itself, on the node's own
console (**⋯ › Open shell with › Console (API)**, or a local login) or a local login on a jump host, with
`ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` (the dialog names the file for the key type), and
approve it; Omniview asks once more in its own confirmation window. The key approved, and written,
is exactly the one shown, named for the host that offered it. As in OpenSSH, an approved key belongs
to the address and port it came from, not to the node name: nodes that share an address share its
key, so pin them in `host_keys` or give each its own `address`. A `host_keys` name that is no node of
the cluster and no jump host pins nothing; the **SSH host key** dialog names it. The key is
appended to the first `known_hosts_files` entry, which must be a file of mode 0600 in a directory only
you can write (0700); the dialog shows the `chmod` that fixes it otherwise. A changed or revoked key,
or one that does not match `host_keys`, is always refused and has no approval: check it on the node,
then remove the old line yourself if the change is expected. Approval is only for people: agents
(MCP) are not offered the SSH actions.

Each node has one SSH connection, opened when a shell needs it and shared by every shell on that
node; it closes a minute after its last shell ends, and keepalives notice a connection that was lost
within about 60 seconds; data that arrives counts as an answer, so a busy shell on a slow link is not
cut off. A new shell on a connection that received nothing for 5 seconds first checks that it still
answers. If it gets no answer within 10 seconds, only that shell fails, with **Node not answering**;
the shells already open keep running until the keepalives decide. At most 9 sessions share one node:
shells, and the node's broker when it runs (so 8 shells fit beside a broker, 9 without one). At most
16 nodes are connected at once.
Stopping the connection, or quitting Omniview, ends every SSH shell. The Shell button opens the mode
`shell` names; the page's ⋯ menu (Open shell with) offers each mode and says why one is not available, and holds the node's SSH host key. A failed shell never
switches modes by itself: its error names the other mode. `pct enter` needs `root` on the node. A
container shell is an error only when `pct enter` itself failed before the container's shell started
(not root, `pct` missing, the container stopped or on another node); a shell you end, with any status,
is not.

Connection data and logs carry no SSH account, address or file path. The node's **SSH host key**
dialog shows the account, address and known-hosts file it uses. An error about an unsafe local file
names it with its path, because the `chmod` that fixes it needs the path; an error about an encrypted
key, a missing key file or a missing `ssh_config` names only the file name.

#### Systems broker

The systems broker is a small read-only Linux program that reads live data the API does not give
(the plugin's live views and metrics use it). It runs on a node only when the cluster's `ssh` section
turns it on, because it means running a program there.

**Update both plugins before you add `keep_broker`:** Proxmox VE 0.6.0 and Ceph 0.4.0 or newer. A
version of either plugin from before that refuses the whole `ssh` section that has the key, and the
Ceph plugin reads this plugin's cluster file too.

```yaml
    ssh:
      user: root
      broker:
        enabled: true               # default false
        command_lines: false        # default false: show people the command lines of processes
        keep_broker: false          # default false: keep the broker on the node between starts (Linux)
```

- **What runs on the node.** The plugin uploads one file, the broker, over the node's SSH
  connection to a private directory in `/tmp` or the account's home directory, checks its SHA-256
  there, and runs it as the SSH account. The upload uses the account's shell and standard tools
  such as `uname` and a `sleep` (with fractions of a second the upload is looked at four times a second; with whole seconds only, once a second). The start times the SSH
  connection: on a link with a round trip under 10 ms the program goes as it is (15.8 MB, no compression, a
  start of about 1.6 s); on any other link it goes as gzip when the node has `gzip` (about 6.4 MB). The
  checksum is of the program as it runs. The broker reads `/proc`, `/sys` and systemd
  over D-Bus.
- **The upload, on a slow link.** The upload ends by progress, not by total time: it fails when no
  byte arrives on the node for 30 seconds, and every upload ends after 15 minutes at the latest (about 7 KiB/s for
  the gzip form, 18 KiB/s for the program as it is). At 0.9 Mbit/s it
  takes 1 to 2 minutes. The page shows "Uploading the broker: 3.1 of 6.4 MB, about 40 s left"
  with a **Cancel** button. The plugin holds the start while you look at something else for a
  moment (up to 3 minutes without any page asking for the node), so the upload is not lost; a
  cancel, stopping the connection or closing the page for good ends it. After a cancel the link can stay
  busy for some seconds, because up to 2 MiB that SSH had already taken still go over it (about 20
  seconds at 0.9 Mbit/s); a start or a question to the node queues behind them. A failure names its own
  cause: a broker that ends at once (with its exit status; its last words are in the plugin's log), a stalled link with the bytes sent, a lost connection, no directory that may run programs,
  no space, a wrong checksum. After two failed uploads the node waits for **Try again**.
- **What stays on the node.** With `keep_broker: false`, the default, nothing stays on the node
  after the broker ends: not the program, not a cache, not a service, timer or entry anywhere.
  With `keep_broker: true` on a Linux node, the broker stays in `$HOME/.systems-broker-kept-v1`
  of the SSH account (mode 0700, one executable per SHA-256, one small reference file per program
  and installation, no secret in it), so that the next start is quicker: over a link of 800 ms and 0.9 Mbit/s the broker
  starts in 12 to 15 seconds, and the Live tab shows data after 30 to 40 seconds, instead of 1 to 2 minutes of upload. It is used only after its owner, rights, size and SHA-256 match the
  program that starts it; a newer version replaces it in the same start, and installations of this
  and the Ceph plugin share an equal version. Nothing runs between starts: no service, no timer, no
  cron entry, no profile change. The node's **SSH host key** dialog says "Broker kept on the node"
  (with version and size), "Not kept on the node" (with the node's reason when it could not keep it)
  or "Another version of the broker is on the node", and has **Remove from the node**, which asks
  you to confirm and is never offered to agents, automation or checks. It removes this
  installation's copy and reference (a copy that another program or computer still uses stays until
  it stops using it) and stops the broker on this node until you press **Try again**; only a removal that worked keeps it
  stopped, a failed one leaves everything as it was and shows why, and there are two outcomes that are not
  known: the copy was removed but the check afterwards got no answer, and the time ran out. The node
  stays stopped then, the pages say that it is not known, and the next check that gets an answer shows what
  the node keeps. The state is asked
  from the node when you open the dialog, also when `keep_broker` is off and a copy from an
  earlier time lies there, and not by a timer; a start with the option off does not read or write
  the kept directory.
- **Starting and stopping.** The broker starts the first time a view needs it and runs until no view
  has used it for 5 minutes, the SSH connection ends, or the connection to the cluster stops. Then it
  ends, and its session directory is removed (the kept copy, with `keep_broker: true`, stays). A start
  whose pages all went away for good is ended after 3 minutes. When
  Omniview vanishes without closing the connection (a dead network path), the broker misses the
  plugin's heartbeats and ends by itself after about 45 seconds (56 s measured on the sandbox), and
  its directory is removed. When every process of the account on the node is killed at once
  (`kill -9`), nothing is left to remove the broker's file: it stays in `/tmp` or the home directory
  until the next start of the broker for the same cluster, node and account removes it.
- **Failed starts.** A start that may pass by itself (the network, a busy node) is tried again only
  after 5 s, 15 s, 1 minute, then every 5 minutes, however often a view asks. A refused login, a
  refused or changed host key, a missing passphrase, two failed uploads in a row (a stalled link, no
  directory the account may write and run programs from, for example both mounted `noexec`, no
  space), a node the broker does not run on
  (not Linux on amd64, or no `sha256sum` or `shasum`) and a cache on this computer that cannot take the
  broker are never tried again by themselves: the view shows the reason and a **Try again** button,
  so an open tab cannot lock the account out (fail2ban).
- **What it may read.** Besides what every account may read, the broker gets two read-only grants,
  each for one view: process inventory, for the threads of a VM's QEMU process in its **Host view**,
  and drive topology, for drives with serial number, WWN, shelf and slot. It gets no control of
  services or processes, no file browsing roots, no package authority, no enclosure commands, and
  no cache on the node (with `keep_broker: true` the broker program itself stays, as described
  above, and nothing else). The process inventory grant is wider than the view needs, a limit of the
  present broker, which has no narrower grant: it lets the broker read the open files and connections
  of any one process the plugin names. The plugin asks only for the threads of the VM's QEMU process.
- **The broker and the API token.** The broker sees what the read-only API token cannot, including
  the guests the token may not see: a node's **Host** tab lists the processes, sockets and volumes
  of every guest on the node, whatever the token's `VM.Audit`. It shows every process of the node and
  of its containers with its user, memory and control group, every socket, systemd services, drive
  serial numbers and WWNs, and, with `command_lines: true`, command lines, which can hold passwords
  and tokens. Give the views only to people who may see all of the node.
- **Root or another account.** The broker runs as the SSH account; there is no way to give it less.
  A Proxmox VE node mounts `/proc` without `hidepid`, so an account other than root sees almost the
  same. Tested on the sandbox (PVE 9.3) with root and the unprivileged account `sbuser`:

  | Feature | Non-root account | Root |
  |---|---|---|
  | Node shell | works | works |
  | Container shell (`pct enter`) | fails: `pct` needs root | works |
  | Broker start | works (uploads to `/tmp`) | works |
  | Live tab, node and guest | every value | every value |
  | Processes, Services, Host view (processes, QEMU threads, interfaces, volumes) | the same rows as root | all |
  | Sockets | every socket, but no owner (reading another user's open files needs root) | owners and their guests |
  | Disks and drives | the same as root on the sandbox's virtual disks; physical shelves and slots not tested | all |
  | API features | not affected | not affected |
- **Limits.** At most 8 brokers run in one cluster, and at most 3 start at once.
- **State.** The node's **SSH host key** dialog shows the broker's state: off, not bundled,
  not running, starting, running, did not start (and why) or stopped, and what the node keeps of it.
  The Live and Host tabs show the progress of a start and the same sentence about what is kept.
- **Failures.** A broker that fails or is stopped affects only the views that need it, never the API
  features.

**Live tab.** A node, a virtual machine and a container have a **Live** tab. While it is open and the
window is visible (and while the broker starts, also when it is hidden), the page asks the broker for values every 2 s; reads less than 2 s apart get the
same answer. Each sample carries the node's own time of measurement. The tab shows:

| Object | Values |
|---|---|
| Node | CPU (with IO wait and steal); memory, with the ZFS cache and the part of it the kernel can free shown apart; pressure (share of time tasks stalled); each disk's throughput, operations, read and write latency per request, and busy share; each interface's throughput, errors and drops; sensors; clock synchronization |
| Guest | From its control group (`qemu.slice/<vmid>.scope` for a VM, `lxc/<vmid>` for a container): CPU cores used, its CPU limit and how often the limit throttled it; memory with its limits, page cache and swap; OOM kills; tasks; pressure; block I/O by device |

Rules for these values:
- The charts hold only the samples since the tab opened (at most 5 minutes). A new broker run
  starts them again, so no line crosses a restart.
- The values are a series of their own and are never joined with the RRD history of the Metrics tab.
- A guest's block I/O counts only what its own tasks submitted. I/O by ZFS or kernel RBD, and
  network storage, is not included, so no rows does not mean nothing was written.
- A missing value is shown as missing, never as zero.
- The Live tab is for people: agents are not offered the action that reads it, because it starts
  the broker.

**Host views.** A node has a **Host** tab, and a virtual machine and a container have a **Host
view** tab. Each view reads the broker once when it opens and again on **Refresh**; nothing is
watched. Two things make a view ask again by itself: while the broker starts, every 2 s, so that the
progress moves; and after a failure that may pass (the link, a time out, a busy or failing API), with
pauses of 2 s, 4 s, 8 s up to 60 s, only while the page is visible. A refusal (the token may not read,
the guest is not there) is not asked again; **Try again** asks at once. No view reads more than its one
node or guest.

| View | What it shows | Order | Filters |
|---|---|---|---|
| Processes (node) | Each process with its PID, user, state, CPU cores, memory, CPU time, threads, control group and the guest that owns it | most CPU, then most memory | name, PID, guest, state |
| Services (node) | systemd services with their state, main PID and last exit status | failed, then running, by name | name, main PID, state |
| Sockets (node) | The node's sockets with up to four processes, and their guests, that own them | listening (TCP `LISTEN`, then unconnected UDP), by local address | name or address, PID, guest, state |
| Disks and drives (node) | Block devices with size, drive (vendor, model, serial), shelf and slot when an enclosure tells them, LVM or ZFS volume and its vmid | by name | name, guest |
| Host view (guest) | The processes of the guest's control group; for a VM the threads of its QEMU process (vCPU, IO, vhost); its tap or veth interfaces with their network device and bridge; its volumes | processes as on the node | name, PID, state |

Rules for these views:
- A view shows at most 2,000 rows, those first in its order, and says how many of how many it shows
  ("Showing 2,000 of 30,412 processes"). Its filters are applied before that cut, so a filter finds
  a row the cut leaves out. The broker itself selects by PID, by socket state, and by a guest's
  control group; the other filters are applied as the rows arrive. A view whose rows have long texts
  stops earlier so that the answer fits what Omniview carries, and says so the same way.
- A guest's Host view asks the broker only for the processes of the guest's control group
  (`qemu.slice/<vmid>.scope`, `lxc/<vmid>`). A broker that cannot select by control group is
  reported as too old; its other processes are never shown as the guest's.
- **CPU cores** is what a process used recently, measured by the broker between two of its samples
  of the process at least 250 ms and at most 30 s apart: 1.00 is one CPU fully busy. A view reads
  the processes, waits a second and reads them again; another view's read in between can make the
  interval shorter, never below 250 ms, and the view does not say how long it was. A process that
  started since the broker's earlier sample has no value, and the view says how many have none.
  **CPU time** is all it used since it started.
- A read that takes longer than 30 s, or more than the broker sends in one read, says "use a filter".
- A process's guest comes from its own control group (`qemu.slice/<vmid>.scope`, `lxc/<vmid>`) in
  the same read, and a process is named by its PID together with its start time, so a reused PID
  never shows another process's guest.
- `tap<vmid>i<n>` and `veth<vmid>i<n>` are the guest's network device `net<n>`; the firewall's
  `fwbr`, `fwln` and `fwpr` interfaces are not a guest's.
- Command lines are hidden unless `command_lines: true`; they are then shown to people only.
- Text from the node is shown without control characters and is cut at a fixed length.
- Like the Live tab, the views are for people: agents are not offered them, because they start the
  broker.

The broker is built into the plugin (`linux/amd64`, version-locked to the plugin) and is never
downloaded. A build without it, such as a plain `go build`, says "not bundled". Before each start the
plugin writes it to `omniview-proxmox/broker/<sha256>` in the user cache directory
(`~/.cache` on Linux). A cache it cannot write is reported as such, with its path, and works again
after **Try again** once it is repaired. Builds of other plugin versions stay there until no plugin
has used them for 7 days.

### 4. Check the token from the Omniview machine

Keep the single quotes; `!` in double quotes triggers shell history expansion.

```sh
curl -H 'Authorization: PVEAPIToken=omniview@pve!omniview=SECRET' \
  https://pve1.example.ts.net:8006/api2/json/version
```

A JSON reply with `"version"` means the network path, certificate and token are good. Add
`--cacert FILE` when using `ca_file`.

### 5. Connect

Connections are loaded when the plugin starts, so restart Omniview (or, in a development
workspace, `omniview-dev plugin dev restart proxmox`) after adding or removing clusters. The
**Cluster config files** setting is likewise marked as requiring a restart: Omniview shows it as
pending until the plugin restarts. Edits to an existing entry apply on its next connect.

Open **Proxmox VE** in the sidebar and click the cluster row; it connects and opens the cluster's
[Summary](#summary-page). Connecting asks the cluster for `ceph status` once; the **Ceph** section
appears only if that succeeds, so a cluster without Ceph shows none (Ceph installed later appears on
the next connect). While connected the plugin issues four GET requests every 10 seconds, plus one
per Ceph view opened since connecting (the Summary page counts as the Ceph Status view), plus one
guest config read per VM or container each minute (see [Relationships](#relationships)).

A failed connect shows one of these errors:

| Error | Cause |
| --- | --- |
| Unauthorized | Wrong `token_id` or `token_secret`, or the token was removed |
| Forbidden | The token lacks `PVEAuditor` on `/` (see privilege separation above) |
| Certificate rejected | `url` host not in the certificate, or the issuer is not trusted; see step 2 |
| Host not found / Timed out / Unavailable | The node is not reachable from the Omniview machine |

### Revoking access

```sh
pveum user token remove omniview@pve omniview
pveum user delete omniview@pve
```

## Resources

| Resource type | Source |
| --- | --- |
| `proxmox::v1::Node` | `GET /cluster/resources?type=node` |
| `proxmox::v1::Storage` | `GET /cluster/resources?type=storage` |
| `proxmox::v1::VirtualMachine` | `GET /cluster/resources?type=vm`, `type == qemu` |
| `proxmox::v1::Container` | `GET /cluster/resources?type=vm`, `type == lxc` |
| `proxmox::v1::CephCluster` | `GET /nodes/{node}/ceph/status`, one object |
| `proxmox::v1::CephPool` | `GET /nodes/{node}/ceph/pool` |
| `proxmox::v1::CephOSD` | `GET /nodes/{node}/ceph/osd`, the `osd` leaves of the CRUSH tree |
| `proxmox::v1::CephMonitor` | `GET /nodes/{node}/ceph/mon` |
| `proxmox::v1::CephManager` | `GET /nodes/{node}/ceph/mgr` |
| `proxmox::v1::CephMetadataServer` | `GET /nodes/{node}/ceph/mds` |
| `proxmox::v1::CephFilesystem` | `GET /nodes/{node}/ceph/fs` |

Objects are the API entries, plus an `omniview` object on guests and storage (see
[Relationships](#relationships)). Cluster resources are identified by Proxmox's cluster-unique `id`
(`node/pve1`, `qemu/100`, `storage/pve1/local`); the types have no scope dimensions (nodes are not
mapped onto namespaces). Ceph objects have no such `id` and are identified by their Ceph name: the
cluster `fsid`, `pool_name`, or `name` (`osd.3`, monitor/manager/MDS IDs, file system name).
Integers keep their exact value end to end.

Connecting checks the API token (`GET /version`) and asks for `ceph status`; a rejected token or an
unreachable API fails the connection. The connection's catalog lists the four cluster types, plus
the Ceph types when an online node answered `ceph status`, so a cluster without Ceph has no Ceph
section. Ceph installed later shows up on the next connect.

Ceph state is cluster-wide but Proxmox serves it only from nodes with Ceph installed. A Ceph
request goes to the node that answered the previous one, falling back to every other online node
in name order. If none answers, the request fails as `UNAVAILABLE` ("Ceph unavailable") with each node's error,
e.g. when Ceph stops answering after connect.

The Ceph Status detail view summarises `ceph status` the way `ceph -s` does: health checks with
their detail, raw capacity, monitors in quorum, managers, OSDs up/in, metadata servers, placement
group states and client I/O. The JSON view keeps the full monitor and manager maps.

Proxmox has no change feed, so while a connection is open each kind is re-read every 10 seconds
and changes are pushed to the UI as best-effort updates. Cluster kinds are watched from connect; a
Ceph kind from the first time its view is opened (Ceph status also from the first Summary page of a
cluster with Ceph). An unreachable cluster shows as a watch error and recovers on the next
successful poll.
Change batches that exceed source transport limits are split; an individual change that exceeds a
limit still fails the source.

A type is read in pages of up to 256 objects, sorted by ID. Tables page through them; the Summary
page, Topology and the home page card use the first page of each kind and say so when a kind has
more.

The backend supplies no presentation metadata: the UI defines the columns of every type.

Each connection carries three labels for the Clusters page: `url`, `token_id` and `tls_verify`
(`"true"`, or `"false"` when `insecure_skip_verify` is set). The token secret is never a label.

## Relationships

The plugin declares relationships for Omniview's resource graph, which the host builds from the
watched objects:

| From | Relationship | To | Source |
| --- | --- | --- | --- |
| VirtualMachine, Container | `runs_on` | Node | the entry's `node` |
| VirtualMachine, Container | `uses` | Storage | volumes in the guest config |
| Storage | `runs_on` | Node | the entry's `node` |
| Task (backup) | `uses` | Storage | the storage its log names |
| VirtualMachine, Container | `proxmox.backs_up_to` | Storage | the storage its last, failed backup was written to |

Proxmox names nodes and storage by bare name, so the plugin writes the target IDs into
`omniview.node` (`node/pve1`) and `omniview.storage` (`["storage/pve1/local-lvm"]`) and the
declarations extract those fields. Storage usage comes from `GET /nodes/{node}/{qemu|lxc}/{vmid}/config`:
disks, EFI/TPM state, CD-ROM images, LXC root and mount points and unused disks, on the storage
entry of the guest's node. Pass-through devices and bind mounts have no storage. Storage content
listings are not used: for a `PVEAuditor` token Proxmox filters guest disks out of them. Each
guest config is re-read after a minute, or at once when the guest moves to another node; a config
that cannot be read keeps its last result, and a guest never read has no `omniview.storage`.

Edges are declared with the `fieldPath` method and an outgoing direction; a snapshot is a
`member_of` its virtual machine or container, a task `runs_on` its node. The plugin no longer
resolves relationships on request.

In the UI:

- **Topology** (connection sidebar): one section per node with the guests running on it, its
  storage, and which storage each guest uses, from the node's neighbourhood in the host graph.
- **Related** (detail page): a guest's node and storage, a node's guests and storage, a storage
  entry's node and guests.
- **Storage** column in the virtual machine and container tables.

### Links to the Ceph plugin

On a cluster with Ceph the records carry the keys of Omniview's link kinds, so that Omniview joins
them to the records of the Ceph plugin's connection to the same Ceph, both ways (Related). The fsid
is the one `ceph status` gave when the connection started; before that, and on a cluster without
Ceph, no record has a key.

| Record | Key | Value | Ceph plugin |
| --- | --- | --- | --- |
| CephCluster (Ceph Status) | holds `ceph.fsid` | the fsid | its connection and cluster hold it: the same cluster |
| CephPool | holds `ceph.pool` | `<fsid>/<pool name>` | its pool holds it: the same pool |
| Node | refers to `ceph.host` (`manages`) | `<fsid>/<node name>` | its CRUSH host of that name, which Ceph gives the node's host name |
| Storage of type rbd | refers to `ceph.pool` (`backed_by`) | `<fsid>/<pool>` (`rbd` when storage.cfg names none) | its pool |

The values are in the record's `keys` object, except the fsid, which the status holds. A storage of
an external Ceph (`monhost` in storage.cfg) and a CephFS storage have no key, and the connection lists
no `ceph.fsid`: a key that two records hold makes them one thing, and a Proxmox VE cluster, a node or
a storage is not its Ceph. The storage configuration (`GET /storage`, `Datastore.Audit`) is read for
it every 10 minutes on a cluster with an rbd storage.

## Checks

The plugin ships check packs (`checks/`) that Omniview 0.37 runs on every connection. Their
findings show in Problems, on Home, as a mark on the rows of the plugin's lists, in the Findings
section of its pages, and under Health on the connection's Summary.

| Check | Finds | Severity |
| --- | --- | --- |
| `node.offline` | a node not online for 5 minutes, not in HA maintenance | error |
| `node.no-quorum` | the node that answers has no quorum | error |
| `node.memory-overcommitted` | guests given more memory than the node has, and 90 % used for 15 minutes | warning |
| `node.certificate-expires` | a certificate of the node ends within 30 days | warning |
| `zfs.pool-unhealthy` | a ZFS pool that is not ONLINE | error |
| `disk.smart-failed` | a disk whose SMART check says FAILED | error |
| `storage.nearly-full` | a storage 90 % full (a shared one told once) | warning |
| `storage.not-active` | a storage enabled on a node and not active there | warning |
| `storage.thin-metadata-full` | an LVM thin pool's metadata 80 % full | warning |
| `vm.io-error` | a VM paused by a failed read or write of a disk | error |
| `vm.` / `container.not-started-at-boot` | the start at the node's boot failed for it or stopped before it, and nobody started it since | error |
| `vm.` / `container.locked` | a lock that no running task holds, 10 minutes after the guest's last task | warning |
| `vm.` / `container.ha-error` | HA state error, fence or recovery | error |
| `vm.` / `container.backup-failed` | the last backup of the guest failed | warning |
| `vm.` / `container.replication-failed` | a replication job failed twice or more | warning |
| `vm.` / `container.not-backed-up` | no enabled backup job includes the guest | info |
| `vm.` / `container.old-snapshot` | a snapshot older than 30 days | info |
| `task.backup-failed` | a backup job that failed before it reached a guest | warning |
| `task.backup-warnings` | the newest run of a backup job ended with warnings, with the first of them | info |

The numbers are parameters that you can change for a connection. A check that cannot read what it
needs says that it cannot tell, and never that all is well: a token with fewer rights than
`PVEAuditor` gives answers of "cannot tell". Info findings are notes: Omniview lists them apart and
does not count them as problems.

Three findings have a fix that runs an action of the plugin, after a preview and your confirmation:
**Resume** a VM paused by an I/O error, **Start** a guest that did not start at boot (the preview
says why the start at boot failed), and **Delete** an old snapshot. Each is held to what the preview
showed: a guest that changed or was replaced since, or a snapshot taken again under its name, is
refused and nothing is written. The other findings have steps to follow by hand.

`disk.smart-failed` reads `GET /nodes/{node}/disks/list`, which runs `smartctl` on every disk of the
node and can wake a disk that sleeps. The plugin reads it at most every six hours for a node, one
node of the cluster at a time, none in the first ten minutes after it first connects to the cluster,
and every node within about an hour of that; a reconnect reads nothing again. Turn the check off to
never read it.

`checks/README.md` says what each check reads and what it costs in requests, from when it counts,
what causes what, and its limits.

## Operations

Guest actions are declared by the plugin as action descriptors and shown by the host: in the detail
page header, in each table row's menu and in the command palette (migrate, clone, run command and
rollback). The host decides which are offered from the guest's `status` and `template` fields (for
example Start only for a stopped guest, Resume only for a paused one) and shows the confirmation
the descriptor declares. Omniview 0.37 adds them to the rows and pages of an installed plugin only
when its package has an extension manifest, which the UI build compiles from `ui/src/extension.ts`.
They stand beside the page's own Shell, Logs and Edit configuration buttons and its ⋯ items (Open
shell with, and on a node SSH host key…). Each needs a privilege beyond `PVEAuditor`; without it the action fails
with **Forbidden** naming the privilege. `PVEVMAdmin` on `/vms` covers guest operations except
guest-agent commands on PVE 8, which require `VM.Monitor`.

Start, shut down, reboot, stop, suspend, resume, run command and rollback ask for confirmation
before running (stop, run command and rollback are marked destructive). Cancelling leaves the guest
unchanged. A rejected parameter comes back with the field it belongs to, so a form can mark it.

| Operation | Kinds | API | Privilege |
| --- | --- | --- | --- |
| Start, Shut down, Reboot, Stop, Suspend/Resume (VMs) | VM, CT | `POST …/status/{action}` | `VM.PowerMgmt` |
| Configuration (`config`, `update-config`) | VM, CT | `GET`/`PUT …/config`, guarded by the config digest | `VM.Config.*` |
| Pending configuration | VM | `GET /nodes/{node}/qemu/{vmid}/pending` | `VM.Audit` |
| Delete (host delete; refused unless the guest is stopped; purges jobs and unreferenced disks) | VM, CT | `DELETE /nodes/{node}/{qemu,lxc}/{vmid}` | `VM.Allocate` |
| Shell, Console (API) | Node, CT, VM (serial console) | `termproxy` + `vncwebsocket` | `Sys.Console` / `VM.Console`, plus a console login (see [setup](#3-write-the-config-file)) |
| Shell, SSH | Node (login shell), CT (`pct enter <vmid>`) | SSH to the node; `GET /cluster/status` for its address | `root` (for `pct`) on the node; `Sys.Audit` on `/` for the address (see [SSH shells](#ssh-shells)) |
| Metrics (CPU, memory, network, disk I/O; node load, IO wait, root disk) | Node, VM, CT | `GET …/rrddata` | `Sys.Audit` / `VM.Audit` |
| Logs (journal of the node or of `ceph-osd@N`, `ceph-mon@…`, `ceph-mgr@…`, `ceph-mds@…`) | Node, Ceph OSD/Monitor/Manager/MDS | `GET /nodes/{node}/syslog` | `Sys.Syslog` |
| Create guest | VM, CT | `POST /nodes/{node}/{qemu,lxc}` | `VM.Allocate` |
| Clone guest | VM, CT | `POST …/clone` | `VM.Clone` |
| Migrate guest | VM, CT | `POST …/migrate` | `VM.Migrate` |
| Guest agent command | VM | `POST …/agent/exec`, `GET …/agent/exec-status` | `VM.GuestAgent.Unrestricted` (PVE 9) or `VM.Monitor` (PVE 8) |
| Create, delete or roll back snapshot | Snapshot | `POST`/`DELETE …/snapshot`, `POST …/snapshot/{name}/rollback` | `VM.Snapshot` / `VM.Snapshot.Rollback` |
| Task status and log | Task | `GET /cluster/tasks`, `GET /nodes/{node}/tasks/{upid}/status` and `/log` | PVE task access permissions |

Guests declare no update mutation: configuration changes go through the `update-config` action,
an object of configuration keys to values (`""` or `null` deletes a key, `digest` rejects a
concurrent change). The resource catalog exposes these operations to MCP clients. Guest creation requires an ID in
the form `qemu/<vmid>` or `lxc/<vmid>` and a `node` field in the input. Guest agent commands
require the QEMU guest agent. A command can continue after its timeout.

A VMID can be used again for another guest. The plugin tells a VM from an earlier one with the same
VMID by the SMBIOS UUID in its config, a container by the `uid` that Proxmox VE 9 puts in its
config, and a snapshot by the time it was taken. Before each action, delete or shell it reads that
again and refuses a guest or snapshot that was replaced since it was listed; the list shows the new
one within a minute, or at once after a refusal. A guest whose config has neither has no such
identity: one recreated with the same VMID counts as the same guest. A guest whose config was never
read (it needs `VM.Audit`) shows without actions, delete and shell.

Writes wait up to a minute for their Proxmox task and report its failure; a task still running then
is reported as such. Config changes Proxmox cannot apply to a running guest stay pending until its
next start, as in the Proxmox web UI. The VM detail page's **Overview** shows the current
and pending values, including removals, and indicates that a shutdown and start is needed. It
refreshes after edits made in the plugin and has a manual refresh for external changes. The node
detail page also lists the guests on that node with their CPU and memory.

Logs use the `log.v2` capability: a node and each Ceph OSD, monitor, manager and metadata server
has one `journal` source (`<node>:<unit|syslog>`, with the `node` and `unit` dimensions, and
since and tail options); a task has one `task` source, its UPID, whose lines carry no timestamps.
Metrics come from the RRD archives: node `cpu`, `iowait` (ratios, 0 to 1), `memory`,
`memory_total`, `rootfs`, `rootfs_total`, `net_in`, `net_out`, `load`; guest `cpu`, `memory`,
`memory_total`, `net_in`, `net_out`, `disk_read`, `disk_write`. The same series are served twice:
as a finite catalog (capability `metric`, current and range shapes), which the host's own views
read, and as native series signals (capability `signals`), which the Metrics tab reads through the
host's `useSignalQuery`. A current read answers the newest RRD sample, and one older than 3 minutes
is `missing`; a range read answers each step of the host's grid with the mean of the samples in it,
and a gap where Proxmox recorded nothing. The tab asks for the last hour on a 1-minute grid, the
last day on 5 minutes and the last week on 30 minutes. A read of more than 64 objects is refused
before Proxmox is asked.

## Summary page

The plugin opens on **Summary**: of the only cluster, or of the one used last when there are several
(Omniview's Home lists them when none was used yet). Opening Summary connects the cluster once. After
a failed connection, or after you disconnect the cluster, Summary shows **Connect** and does not
connect by itself. **Clusters**, the first entry of the sidebar, leads to the [Clusters
page](#clusters-page). Summary is built from the same 10-second poll as the tables:

- **Health**: what the plugin's checks found on the connection (see Checks), Ceph's health in one
  row ("Ceph: HEALTH_WARN, 2 warnings", muted checks left out) with a link to the Ceph Status page
  that lists its checks, and a failed last refresh. It says that nothing is wrong only when
  the checks judged everything and found nothing; checks that could not judge a type are named.
- **Capacity**: CPU and memory of online nodes (CPU weighted by core count), with the vCPUs and
  memory configured on running guests; storage summed over available storage, shared storage
  counted once (storages on the same disk or Ceph pool each count, as in Proxmox's datacenter
  summary); Ceph usage, health, OSDs, monitor quorum and client I/O, on clusters where connecting
  found Ceph. The card is left out while Proxmox cannot reach Ceph.
- **Workloads**: nodes online, and running, stopped and other VMs and containers; templates are
  counted apart. Each card opens its table.
- **Nodes** (CPU, memory, guests running/total, uptime), **Storage** (fullest first), and the five
  running guests using the most CPU cores and the most memory. Rows open the resource drawer.

## Clusters page

The page lists every configured cluster with its API URL under its name (where no
failure or description is to be said there), a warning when TLS verification is off, and Connect and
Disconnect. A connected cluster also shows three figures: online nodes, running guests (VMs and
containers, templates excluded) and memory use across online nodes. With no cluster configured it
offers to open the plugin settings.

## Diagnostics

The plugin records traces for API requests, tasks, sources, console sessions, and resource operations.
It reports six bounded measurements through SDK diagnostics: `api.calls`, `api.duration`,
`terminal.sessions`, `task.waits`, `connection.checks`, and `source.polls`.
Each name has the prefix `omniview.plugin.self.`.
Measurements do not include resource identifiers, request bodies, credentials, or provider error text.

## Development

```sh
make init       # pnpm install
make test       # go test + UI typecheck and tests
make build      # build/bin/plugin and ui/dist
make broker     # pkg/broker/embedded: the linux/amd64 systems broker of the pinned module version
make package    # dist/proxmox-<os>_<arch>.tar.gz, made with `ov plugin pack` and checked with `ov plugin verify`
```

`make broker` runs `scripts/embed-broker.sh` of the `github.com/omniviewdev/systems-broker`
version that `go.mod` pins. It builds the broker from that version's source, taken from the module
cache, with the exact Go version that module names; it stops if the Go version differs or `go.mod`
replaces the module. It writes the binary and its manifest to
`pkg/broker/embedded/` (ignored by git), and `make package` runs it first. The tests check that an
embedded broker is the pinned version and speaks the client's wire version.

### Development workspace

The plugin is developed in a named Omniview development workspace, which builds it, runs Vite
for UI hot reload and rebuilds the Go backend on save. From the Omniview host checkout, with the
collection at `$ROOT`:

```sh
DEV="$(task --silent dev:cli:build)"
"$DEV" repository add proxmox --source "$ROOT/omniview-plugin-proxmox" \
  --ref origin/main --directory omniview-plugin-proxmox --root "$ROOT"
"$DEV" workspace edit WORKSPACE --root "$ROOT" --add-repo proxmox --add-plugin proxmox --apply
"$DEV" plugin dev status proxmox --workspace "$ROOT/workspaces/WORKSPACE"
```

`--apply` rebuilds and restarts the whole workspace. Edit the workspace worktree
(`$ROOT/workspaces/WORKSPACE/omniview-plugin-proxmox`, on the workspace's feature branch), not the
source checkout. Each Go rebuild restarts the plugin and drops open connections; reconnect from
the cluster page. See `omniview/docs/development-cli.md` for the workspace commands.

## Releasing

Push a `vX.Y.Z` tag. `.github/workflows/publish.yaml` runs on the `homelab` runners, tests,
cross-compiles every platform, publishes `X.Y.Z` to the marketplace at the `OMNIVIEW_API_URL`
repository variable as `mononen/proxmox`, and creates a GitHub release with the archives. The tag
overrides the `version` in `plugin.yaml`.

Every release, prereleases included, needs release notes in `docs/releases/<version>.md`, committed
before tagging. The workflow fails before the build if the file is missing or has only headings or
comments, including on a dry run.
Feature-channel builds do not need it.

Version 0.5.2 requires Omniview 0.37.0 or later and Go 1.27 to build, and uses plugin-sdk v0.86.0
(resource wire version 5) with the `@omniviewdev/kit` UI and Systems Broker v0.2.0; the 0.3 plugin
cannot run on the new host and this one cannot run on the old. `make package` builds the backend
for each platform, builds the UI with `omniviewBundleV1()` (which writes `ui/dist/ui-facts.json`)
and runs `ov plugin pack`, which adds `contract.json`. The `native` representation remains
revision `1`. See [MIGRATING.md](MIGRATING.md). Version 0.6.0 uses Systems Broker v0.4.0, and 0.6.1 uses v0.4.1.

The workflow needs the `OMNIVIEW_API_URL` and `OMNIVIEW_STORAGE_HOST` repository variables and the
`OMNIVIEW_API_KEY` secret. To build without publishing, run the workflow by hand with a version and
`dry-run` checked.
