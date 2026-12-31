import { useEffect } from 'react';

// A removal from the node changes what every page that shows that node's broker says: the Live and Host tabs and the
// SSH host key dialogs. The dialog that removed it announces it with the connection and the node; the other pages of
// that node read their state again at once, so that none says "Broker kept on the node" or "Running" until somebody
// asks. Pages of other nodes and clusters ignore it, and a page that is hidden reads when it is shown again.
const CHANGED = 'omniview-proxmox-broker-changed';

export type BrokerChange = { readonly connection: string; readonly node: string };

export function announceBrokerChange(change: BrokerChange): void {
  window.dispatchEvent(new CustomEvent<BrokerChange>(CHANGED, { detail: change }));
}

/** Calls `onChange` whenever a removal on `node` of `connection` was announced. */
export function useBrokerChanged(connection: string, node: string, onChange: () => void): void {
  useEffect(() => {
    let missed = false;
    const heard = (event: Event) => {
      const change = (event as CustomEvent<BrokerChange>).detail;
      if (change.connection !== connection || change.node !== node) return;
      if (document.visibilityState === 'visible') onChange();
      else missed = true;
    };
    const shown = () => {
      if (missed && document.visibilityState === 'visible') {
        missed = false;
        onChange();
      }
    };
    window.addEventListener(CHANGED, heard);
    document.addEventListener('visibilitychange', shown);
    return () => {
      window.removeEventListener(CHANGED, heard);
      document.removeEventListener('visibilitychange', shown);
    };
  }, [connection, node, onChange]);
}
