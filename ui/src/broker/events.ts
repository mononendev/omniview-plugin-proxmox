import { useEffect } from 'react';

// A removal from the node changes what every page that shows the broker says: the Live and Host tabs and the SSH
// host key dialog. The page that removed it announces it, and the others read their state again at once, so that none
// says "Broker kept on the node" or "Running" until somebody asks.
const CHANGED = 'omniview-proxmox-broker-changed';

export function announceBrokerChange(): void {
  window.dispatchEvent(new Event(CHANGED));
}

/** Calls `onChange` whenever a page announced a change of the broker on a node. */
export function useBrokerChanged(onChange: () => void): void {
  useEffect(() => {
    window.addEventListener(CHANGED, onChange);
    return () => window.removeEventListener(CHANGED, onChange);
  }, [onChange]);
}
