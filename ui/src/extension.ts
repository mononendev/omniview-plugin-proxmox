import { definePlugin } from '@omniviewdev/runtime/ui/extensions/v2';

// The plugin offers nothing to other plugins. The descriptor is here because Omniview 0.37 adds the backend actions (Start, Stop, Migrate and the others) to the rows and the detail pages of an installed plugin
// only if its package has an extension manifest, and this file is what the manifest is compiled from. A plugin that a development server links does not show the difference.
export default definePlugin({ id: 'proxmox' });
