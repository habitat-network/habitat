import {
  Field,
  FieldDescription,
  FieldLabel,
  Input,
} from "internal/components/ui";

export type CredentialField = {
  name: string;
  label: string;
  secret: boolean;
  optional: boolean;
};

// CredentialFields are the inputs of a form provider's connect form. A secret
// field is a password input.
export function CredentialFields({
  idPrefix,
  fields,
  values,
  onChange,
  hint,
}: {
  idPrefix: string;
  fields: CredentialField[];
  values: Record<string, string>;
  onChange: (name: string, value: string) => void;
  // What to say under a field's input, if anything.
  hint?: (field: CredentialField) => string | undefined;
}) {
  return fields.map((f) => {
    const id = `${idPrefix}-${f.name}`;
    const help = hint?.(f);
    return (
      <Field key={f.name}>
        <FieldLabel htmlFor={id}>{f.label}</FieldLabel>
        <Input
          id={id}
          name={f.name}
          type={f.secret ? "password" : "text"}
          autoComplete="off"
          required={!f.optional}
          value={values[f.name] ?? ""}
          onChange={(e) => onChange(f.name, e.target.value)}
        />
        {help && <FieldDescription>{help}</FieldDescription>}
      </Field>
    );
  });
}
