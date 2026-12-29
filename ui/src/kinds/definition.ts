import type { Cell, IconName, KindTileTone, StatusRole } from '@omniviewdev/kit';

import type { Entry } from '../data/entries';

/** The sidebar's categories, in order. */
export type Category = 'Compute' | 'Cluster' | 'Ceph' | 'Activity';

export const CATEGORY_ORDER: readonly Category[] = ['Compute', 'Cluster', 'Ceph', 'Activity'];

/** How a column sorts: by its text in natural order, or by a number. */
export type Sort = 'text' | 'number';

/** One column of a kind's table. The cell is a kit `Cell`, drawn by the host's table. */
export type KindColumn = {
  readonly id: string;
  readonly header: string;
  /** `id`: the name column, which carries the row's identity. */
  readonly fit: 'id' | 'flex' | 'fixed';
  readonly width?: number;
  readonly align?: 'end';
  readonly cell: (entry: Entry) => Cell;
  readonly sort?: Sort;
  /** The value the column sorts by; absent: the cell's text. */
  readonly sortValue?: (entry: Entry) => string | number | undefined;
};

/** What one resource type is, to the plugin: its words, its tile, its columns. Everything the list page and the page of one object read of a type. */
export type KindDefinition = {
  /** The type's id in the plugin's catalog. */
  readonly type: string;
  /** The key of the type's list page, and the sidebar's entry. */
  readonly page: string;
  /** The key of the page of one object of the type. */
  readonly detailPage: string;
  /** The type as the platform spells it ("Virtual machine"). */
  readonly kind: string;
  readonly nouns: { readonly one: string; readonly other: string };
  readonly category: Category;
  readonly tile: { readonly icon: IconName; readonly tone: KindTileTone };
  readonly columns: readonly KindColumn[];
  /** What a person calls an object: the page's heading and a row's label. */
  readonly name: (entry: Entry) => string;
  /** The column the list opens sorted by. */
  readonly defaultSort: { readonly column: string; readonly direction: 'ascending' | 'descending' };
  /** The state the object is in, in words and as a role, for the page's header. */
  readonly state?: (entry: Entry) => { readonly label: string; readonly role: StatusRole } | undefined;
  /** Rows the Summary of an object's page adds after its columns. */
  readonly summaryRows?: (entry: Entry) => readonly { readonly id: string; readonly label: string; readonly cell: Cell }[];
};
