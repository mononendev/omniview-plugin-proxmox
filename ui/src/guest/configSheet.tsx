import { Field, FormActions, Notice, NumberInput, Select, Sheet, Stack, TextArea, TextInput, Toggle } from '@omniviewdev/kit';
import { callAction, jsonToValue, parseAppError, runAction, valueToJSON } from '@omniviewdev/runtime/ui/v2';
import { useEffect, useMemo, useState } from 'react';

import { PLUGIN_ID } from '../constants';
import type { Entry } from '../data/entries';
import { kindOf } from '../kinds';

import { type ConfigField, type ConfigValues, changedValues, configFields, fieldErrors, initialValues, selectOptions, validate } from './guestConfig';
import { configChanged } from './pending';

type Loaded = { readonly values: ConfigValues; readonly digest: string };

export type ConfigSheetProps = {
  readonly entry: Entry;
  readonly onClose: () => void;
};

/**
 * Edits the common settings of a VM or container, in a kit sheet. It reads the guest's current `/config` through the `config` action, then sends only the changed keys (`''` deletes a key) with
 * the config digest through `update-config`, so a concurrent edit is refused instead of overwritten. A key the backend refuses comes back in `fields` and is told beside its field.
 */
export function ConfigSheet({ entry, onClose }: ConfigSheetProps) {
  const fields = useMemo(() => configFields(entry.type), [entry.type]);
  const [loaded, setLoaded] = useState<Loaded>();
  const [loadError, setLoadError] = useState<string>();
  const [values, setValues] = useState<ConfigValues>({});
  const [serverErrors, setServerErrors] = useState<Record<string, string>>({});
  const [submitError, setSubmitError] = useState<string>();
  const [saving, setSaving] = useState(false);

  // The guest list is delivered again on every poll, with new record objects for the same guest. The sheet reads the configuration once, for the guest it was opened on, and keeps what the
  // person typed: it holds that guest's route and reference from the first render.
  const [target] = useState(() => ({ route: entry.record.route, reference: entry.record.record.reference, id: entry.id }));
  useEffect(() => {
    const abort = new AbortController();
    callAction({ pluginID: PLUGIN_ID, request: { route: target.route, action: 'config', input: jsonToValue({}), reference: target.reference }, signal: abort.signal })
      .then((answer) => {
        const { config, digest } = valueToJSON(answer) as { config?: Record<string, unknown>; digest?: string };
        const initial = initialValues(fields, config ?? {});
        setLoaded({ values: initial, digest: digest ?? '' });
        setValues(initial);
      })
      .catch((error: unknown) => {
        if (!abort.signal.aborted) setLoadError(parseAppError(error).detail);
      });
    return () => abort.abort();
  }, [target, fields]);

  const localErrors = useMemo(() => validate(fields, values), [fields, values]);
  const changes = useMemo(() => (loaded ? changedValues(fields, loaded.values, values) : {}), [fields, loaded, values]);
  const changed = Object.keys(changes).length > 0;
  const valid = Object.keys(localErrors).length === 0;

  const setValue = (key: string, value: string | boolean) => {
    setValues((previous) => ({ ...previous, [key]: value }));
    setServerErrors(({ [key]: _told, ...rest }) => rest);
  };

  const submit = async () => {
    if (!loaded || !changed || !valid) return;
    setSaving(true);
    setSubmitError(undefined);
    const input: Record<string, unknown> = { ...changes };
    if (loaded.digest !== '') input.digest = loaded.digest;
    const outcome = await runAction({ pluginID: PLUGIN_ID, request: { route: target.route, action: 'update-config', input: jsonToValue(input), reference: target.reference } });
    setSaving(false);
    if (outcome.status === 'ok') {
      configChanged(target.route.connection, target.id);
      onClose();
    } else if (outcome.status === 'error') {
      const { byKey, rest } = fieldErrors(fields, outcome.fields, outcome.message);
      setServerErrors(byKey);
      setSubmitError(rest === '' ? undefined : rest);
    }
    // `cancelled` and `denied` say nothing: the person (or the host) stopped it, and the sheet stays as it was.
  };

  const name = kindOf(entry.type)?.name(entry) ?? entry.id;
  let body;
  if (loadError !== undefined) {
    body = <Notice tone="error" title="Could not read the configuration">{loadError}</Notice>;
  } else if (loaded === undefined) {
    body = <Notice tone="info" live="status">Reading the configuration…</Notice>;
  } else {
    body = (
      <Stack gap={12}>
        {submitError === undefined ? null : <Notice tone="error" live="alert">{submitError}</Notice>}
        {fields.map((field) => (
          <ConfigInput key={field.key} field={field} value={values[field.key]} error={localErrors[field.key] ?? serverErrors[field.key]} disabled={saving} onChange={(value) => setValue(field.key, value)} />
        ))}
      </Stack>
    );
  }

  return (
    <Sheet
      title={`Edit ${name}`}
      icon="settings-2"
      size="standard"
      onClose={onClose}
      {...(saving ? { closeDisabledReason: 'Saving the configuration' } : {})}
      footer={
        <FormActions
          primary={{ label: 'Save', onSelect: () => void submit(), busy: saving, ...(loaded === undefined ? { disabledReason: 'The configuration is not read yet' } : !changed ? { disabledReason: 'Nothing changed' } : !valid ? { disabledReason: 'Fix the fields first' } : {}) }}
          cancel={{ label: 'Cancel', onSelect: onClose }}
        />
      }
    >
      {body}
    </Sheet>
  );
}

type InputProps = {
  readonly field: ConfigField;
  readonly value: string | boolean | undefined;
  readonly error: string | undefined;
  readonly disabled: boolean;
  readonly onChange: (value: string | boolean) => void;
};

function ConfigInput({ field, value, error, disabled, onChange }: InputProps) {
  const disabledReason = disabled ? 'Saving the configuration' : undefined;
  const message = error === undefined ? undefined : ({ kind: 'error', text: error } as const);
  const help = field.description;

  if (field.kind === 'switch') {
    return (
      <Field label={field.label} {...(help === undefined ? {} : { help })} {...(message === undefined ? {} : { message })}>
        <Toggle checked={value === true} onCheckedChange={onChange} {...(disabledReason === undefined ? {} : { disabledReason })} />
      </Field>
    );
  }

  const text = typeof value === 'string' ? value : '';
  let control;
  if (field.kind === 'textarea') {
    control = <TextArea value={text} onValueChange={onChange} rows={3} width="fill" {...(disabledReason === undefined ? {} : { disabledReason })} />;
  } else if (field.kind === 'select') {
    control = <Select value={text} options={selectOptions(field, text)} onValueChange={onChange} width="fill" {...(disabledReason === undefined ? {} : { disabledReason })} />;
  } else if (field.kind === 'integer') {
    control = (
      <NumberInput value={text} onValueChange={onChange} {...(field.min === undefined ? {} : { min: field.min })} {...(field.placeholder === undefined ? {} : { placeholder: field.placeholder })} {...(disabledReason === undefined ? {} : { disabledReason })} />
    );
  } else {
    control = <TextInput value={text} onValueChange={onChange} width="fill" {...(field.placeholder === undefined ? {} : { placeholder: field.placeholder })} {...(disabledReason === undefined ? {} : { disabledReason })} />;
  }

  return (
    <Field label={field.label} {...(help === undefined ? {} : { help })} {...(message === undefined ? {} : { message })}>
      {control}
    </Field>
  );
}
