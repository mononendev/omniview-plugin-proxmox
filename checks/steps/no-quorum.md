# The cluster has no quorum

1. On the node, read the state. These commands change nothing:
   - `pvecm status`: how many votes are expected, and how many are there.
   - `corosync-cfgtool -s`: the state of each corosync link.
   - `journalctl -u corosync -u pve-cluster --since -1h`
2. Bring the missing nodes back, or repair the cluster network: quorum returns by itself when a majority of the votes is back.
3. Only when the other nodes are certainly down and stay down, a node can be made quorate alone.

   **Warning:** two halves that each think they have quorum write different configurations, and HA can start a guest twice.

   `pvecm expected 1`
