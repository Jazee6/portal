import { useForm } from "@tanstack/react-form";
import * as v from "valibot";
import { Button } from "@/components/ui/button";
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
import { m } from "@/paraglide/messages.js";

// 显示名表单。Host 会再去掉控制字符并截断到 64 个字符（docs/protocol.md §4）。
export function NameForm({
  defaultName,
  onSubmit,
  onBack,
}: {
  defaultName: string;
  onSubmit: (name: string) => void | Promise<void>;
  onBack?: () => void;
}) {
  const schema = v.object({
    name: v.pipe(
      v.string(),
      v.trim(),
      v.minLength(1, m.name_required()),
      v.maxLength(64, m.name_too_long()),
    ),
  });
  const form = useForm({
    defaultValues: { name: defaultName },
    validators: { onSubmit: schema },
    onSubmit: ({ value }) => onSubmit(value.name.trim()),
  });

  return (
    <form
      noValidate
      onSubmit={(e) => {
        e.preventDefault();
        void form.handleSubmit();
      }}
    >
      <FieldGroup>
        <form.Field name="name">
          {(field) => {
            const invalid = field.state.meta.errors.length > 0;
            return (
              <Field data-invalid={invalid || undefined}>
                <FieldLabel htmlFor={field.name}>{m.name_title()}</FieldLabel>
                <Input
                  id={field.name}
                  autoFocus
                  autoComplete="nickname"
                  aria-invalid={invalid || undefined}
                  value={field.state.value}
                  onBlur={field.handleBlur}
                  onChange={(e) => field.handleChange(e.target.value)}
                />
                <FieldDescription>{m.name_description()}</FieldDescription>
                <FieldError errors={field.state.meta.errors} />
              </Field>
            );
          }}
        </form.Field>
        <form.Subscribe selector={(s) => s.isSubmitting}>
          {(submitting) => (
            <Field orientation="horizontal">
              <Button type="submit" disabled={submitting}>
                {submitting && <Spinner />}
                {m.enter()}
              </Button>
              {onBack && (
                <Button type="button" variant="ghost" onClick={onBack}>
                  {m.back()}
                </Button>
              )}
            </Field>
          )}
        </form.Subscribe>
      </FieldGroup>
    </form>
  );
}
