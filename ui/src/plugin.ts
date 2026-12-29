import type { IconName, KindTileTone } from '@omniviewdev/kit';

/** What the plugin is called in the window, on its rail entry and its Clusters page. */
export const PLUGIN_NAME = 'Proxmox VE';

/** The tile of the plugin's pages and of its connections: the glyph of its rail entry, in its accent. */
export const TILE = { icon: 'server-cog', tone: 'orange' } as const satisfies { readonly icon: IconName; readonly tone: KindTileTone };
