import { describe, expect, it } from 'vitest';

import { UNSET, changedValues, configFields, fieldErrors, initialValues, selectOptions, validate } from './guestConfig';
import { RESOURCE_KEYS } from '../constants';

const fields = configFields(RESOURCE_KEYS.virtualMachine);
const config = { name: 'web', cores: 4, memory: 2048, onboot: 1, cpu: 'host,flags=+aes', description: 'frontend', tags: 'prod;web' };

describe('the form of a guest’s configuration', () => {
  it('has the keys of its kind', () => {
    expect(configFields(RESOURCE_KEYS.container).map((field) => field.key)).toContain('hostname');
    expect(fields.map((field) => field.key)).toContain('ostype');
    expect(fields.map((field) => field.key)).not.toContain('hostname');
  });

  it('reads switches from 1/0, selects as unset when absent, and numbers as text', () => {
    const values = initialValues(fields, config);
    expect(values).toMatchObject({ onboot: true, protection: false, cores: '4', ostype: UNSET, cpu: 'host,flags=+aes', balloon: '' });
  });

  it('offers the current value of a select when it is not one of the options', () => {
    const cpu = fields.find((field) => field.key === 'cpu')!;
    expect(selectOptions(cpu, 'host,flags=+aes').at(-1)).toEqual({ value: 'host,flags=+aes', label: 'host,flags=+aes' });
    expect(selectOptions(cpu, 'host').some((option) => option.value === 'host,flags=+aes')).toBe(false);
  });

  it('refuses a whole number that is not one or is under its minimum, and nothing else', () => {
    const initial = initialValues(fields, config);
    expect(validate(fields, { ...initial, cores: 'x', memory: '8', sockets: '' })).toEqual({ cores: 'Enter a whole number.', memory: 'At least 16.' });
    expect(validate(fields, initial)).toEqual({});
  });

  it('sends only the keys that changed: numbers as numbers, switches as 0/1, and an empty value to delete a key', () => {
    const initial = initialValues(fields, config);
    const edited = { ...initial, cores: '8', onboot: false, description: '', cpu: UNSET, tags: 'prod;web;edge' };
    expect(changedValues(fields, initial, edited)).toEqual({ cores: 8, onboot: 0, description: '', cpu: '', tags: 'prod;web;edge' });
    expect(changedValues(fields, initial, initial)).toEqual({});
  });
});

describe('the answer to a refused write', () => {
  it('puts the sentence of each key beside its field, and the rest above the fields', () => {
    const answered = { '/memory': 'value must be at least 16', '/digest': 'the configuration changed', '/nothing~1here': 'unknown' };
    expect(fieldErrors(fields, answered, 'Proxmox refused the configuration.')).toEqual({
      byKey: { memory: 'value must be at least 16' },
      rest: 'digest: the configuration changed nothing/here: unknown',
    });
  });

  it('says the message when the backend named no field', () => {
    expect(fieldErrors(fields, undefined, 'The configuration changed since it was read.')).toEqual({ byKey: {}, rest: 'The configuration changed since it was read.' });
    expect(fieldErrors(fields, { '/cores': 'must be at least 1' }, 'invalid')).toEqual({ byKey: { cores: 'must be at least 1' }, rest: '' });
  });
});
