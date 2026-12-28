# A storage is not active

1. Read why Proxmox VE cannot activate it. These commands change nothing:
   - `pvesm status --storage <storage>`
   - `journalctl -u pvestatd --since -15min`: the reason of the last activation.
   - For NFS or CIFS: `showmount -e <server>` or `pvesm scan cifs <server>`, and `ping <server>`.
   - For a mount point: `findmnt <path>`.
2. Repair what it needs: the server, the network, the mount (`mount <path>`), or the pool (`zpool import <pool>`).
3. A storage that must not be on this node: in Datacenter › Storage, restrict it to the nodes that have it. One that is not used any more: disable it.
