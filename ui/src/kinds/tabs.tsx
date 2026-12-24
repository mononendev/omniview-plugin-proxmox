import { CodeEditor, ObjectTree, type ObjectCopy } from '@omniviewdev/kit';

import type { Entry } from '../data/entries';

/** Every other top-level field of the native object, as a tree: nested objects collapsed, any value copyable. The plugin's reference object is part of the body and stays in it. */
export function FieldsTab({ entry }: { readonly entry: Entry }) {
  return (
    <ObjectTree
      label={`Fields of ${entry.id}`}
      value={entry.data}
      expandDepth={1}
      search
      height="fill"
      onCopy={(copy: ObjectCopy) => {
        void navigator.clipboard?.writeText(copy.text);
      }}
    />
  );
}

/** The native object as JSON, read-only. */
export function JsonTab({ entry }: { readonly entry: Entry }) {
  return <CodeEditor uri={`omniview://proxmox/${encodeURIComponent(entry.record.addressKey)}.json`} language="json" readOnly value={JSON.stringify(entry.data, null, 2)} accessibleLabel={`JSON of ${entry.id}`} />;
}
