# A node is offline

1. Look at the node from another node of the cluster. These commands change nothing:
   - `pvecm status`: is the node a member, and is the cluster quorate?
   - `ha-manager status`: does HA fence the node, or move its guests?
   - `ping <address of the node>` on the cluster network.
2. Look at the node itself: its console (IPMI, iLO, iDRAC or a screen), its power and its network links.
3. On the node, once you can log in: `journalctl -b -1 -p err` shows the errors of the boot before, and `systemctl status corosync pve-cluster` shows whether it joins the cluster.
4. To take a node down on purpose, turn HA maintenance mode on first: `ha-manager crm-command node-maintenance enable <node>`. The check leaves a node in maintenance alone.

**Warning:** do not remove an offline node from the cluster (`pvecm delnode`) while it can still come back: a node that returns after it was removed can break the cluster.
