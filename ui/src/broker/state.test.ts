import { describe, expect, it } from 'vitest';

import { brokerOf, keptWords, removable, startingWords, stopsPolling, uploadShare } from './state';

const starting = (extra: Record<string, unknown>) => brokerOf({ state: 'starting', phase: 'uploading', bytesSent: 3_100_000, bytesTotal: 6_200_000, ...extra });

describe('the words of the broker', () => {
  it('says how much of the upload arrived on the node and how long it takes, in the same words in both plugins', () => {
    expect(startingWords(starting({ secondsLeft: 41 }))).toBe('Uploading the broker: 3.1 of 6.2 MB, about 41 s left');
    expect(startingWords(starting({}))).toBe('Uploading the broker: 3.1 of 6.2 MB');
    expect(uploadShare(starting({}))).toBe(50);
  });

  it('shows minutes from 90 s, never more than the total, and no numbers without a total', () => {
    expect(startingWords(starting({ secondsLeft: 89 }))).toMatch(/about 89 s left$/);
    expect(startingWords(starting({ secondsLeft: 90 }))).toMatch(/about 2 min left$/);
    expect(startingWords(starting({ bytesSent: 7_000_000 }))).toBe('Uploading the broker: 6.2 of 6.2 MB');
    expect(startingWords(starting({ bytesTotal: 0 }))).toBe('Uploading the broker…');
    expect(uploadShare(starting({ bytesSent: 9_000_000 }))).toBe(100);
  });

  it('says the bytes of the upload of either form: the program as it is on a fast link, gzip on a slow one', () => {
    expect(startingWords(starting({ bytesSent: 7_900_000, bytesTotal: 15_823_008 }))).toBe('Uploading the broker: 7.9 of 15.8 MB');
    expect(startingWords(starting({ bytesSent: 3_100_000, bytesTotal: 6_431_514 }))).toBe('Uploading the broker: 3.1 of 6.4 MB');
  });

  it('names the other steps of a start, and shows no share before the upload', () => {
    expect(startingWords(brokerOf({ state: 'starting', phase: 'waiting' }))).toMatch(/turn to upload/);
    expect(startingWords(brokerOf({ state: 'starting', phase: 'verifying' }))).toMatch(/unpacking and checking/);
    expect(startingWords(brokerOf({ state: 'starting' }))).toMatch(/Connecting/);
    expect(uploadShare(brokerOf({ state: 'starting', phase: 'connecting' }))).toBe('indeterminate');
  });

  it('says what the node keeps, as the node said it', () => {
    expect(keptWords(brokerOf({ kept: { state: 'kept', version: 'v0.4.0', size: 15_823_008 } }).kept)).toBe('Broker kept on the node: v0.4.0, 15.8 MB');
    expect(keptWords(brokerOf({ kept: { state: 'none' } }).kept)).toBe('Not kept on the node');
    expect(keptWords(brokerOf({ kept: { state: 'none', notKeptBecause: 'the file system of the SSH account’s home directory has no space left for it' } }).kept)).toBe(
      'Not kept on the node: the file system of the SSH account’s home directory has no space left for it',
    );
    expect(keptWords(brokerOf({ kept: { state: 'foreign_version' } }).kept)).toBe('Another version of the broker is on the node');
  });

  it('says nothing of what nobody asked the node, and offers the removal only where a copy lies', () => {
    expect(keptWords(brokerOf({ kept: { state: 'unknown' } }).kept)).toBeUndefined();
    expect(keptWords(brokerOf({}).kept)).toBeUndefined();
    expect(['kept', 'none', 'foreign_version', 'unknown'].map((state) => removable(brokerOf({ kept: { state, ownReference: true } }).kept))).toEqual([true, false, true, false]);
    // A copy that only others use is not this plugin's to remove.
    expect(['kept', 'foreign_version'].map((state) => removable(brokerOf({ kept: { state } }).kept))).toEqual([false, false]);
  });

  it('keeps asking while a start goes on, and stops where nothing changes before the person acts', () => {
    expect(stopsPolling(brokerOf({ state: 'starting' }))).toBe(false);
    expect(stopsPolling(brokerOf({ state: 'failed', retryAt: '2026-12-31T10:00:00Z' }))).toBe(false);
    for (const stopped of [{ state: 'off' }, { state: 'not_bundled' }, { state: 'failed', needsRetry: true }, { state: 'idle', canceled: true }]) expect(stopsPolling(brokerOf(stopped))).toBe(true);
  });
});
