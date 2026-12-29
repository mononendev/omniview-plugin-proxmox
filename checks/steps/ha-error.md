# HA cannot keep a guest in its state

1. Read why. These commands change nothing:
   - `ha-manager status`
   - `journalctl -u pve-ha-crm -u pve-ha-lrm --since -1h` on the node of the guest.
   - The task list of the guest: its last start or migration, and why it failed.
2. In the state fence or recovery, HA waits for the failed node to be fenced and then starts the guest elsewhere. Bring the node back, or wait for HA.
3. In the state error, repair the cause, then reset the state.

   **Warning:** setting the state to started starts the guest. Make sure it does not run on another node already.

   `ha-manager set <sid> --state disabled`, then `ha-manager set <sid> --state started`. The sid is `vm:<vmid>` or `ct:<vmid>`.
