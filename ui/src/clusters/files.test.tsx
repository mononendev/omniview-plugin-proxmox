import { fireEvent, render, screen } from '@testing-library/react';
import { expect, it, vi } from 'vitest';

import { clusterFilesOf } from './files';
import { FileNotice } from './page';

const only = (item: Record<string, unknown>) => clusterFilesOf({ files: [{ file: '~/clusters.yaml', state: 'read', reason: '', newer: false, ssh: [], ...item }] })[0]!;

it('says which file was not loaded, why, and what helps', () => {
  const retry = vi.fn();
  render(<FileNotice file={only({ state: 'failed', reason: 'line 7: unknown key "broker"', newer: true })} retry={retry} />);
  expect(screen.getByText('~/clusters.yaml was not loaded')).toBeInTheDocument();
  expect(screen.getByText(/line 7: unknown key "broker".*written for a newer version/)).toBeInTheDocument();
  fireEvent.click(screen.getByRole('button', { name: 'Read again' }));
  expect(retry).toHaveBeenCalledOnce();
});

it('names a cluster whose ssh section was refused, and says nothing of a file that was read', () => {
  const { rerender, container } = render(<FileNotice file={only({ ssh: [{ cluster: 'East', reason: 'line 9: unknown key "hosts"' }] })} retry={vi.fn()} />);
  expect(screen.getByText('East: the ssh section was refused')).toBeInTheDocument();
  rerender(<FileNotice file={only({})} retry={vi.fn()} />);
  expect(container).toBeEmptyDOMElement();
  expect(clusterFilesOf(undefined)).toEqual([]);
});
