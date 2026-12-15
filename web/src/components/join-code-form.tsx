import { useForm } from "@tanstack/react-form";
import { useRef, useState } from "react";
import * as v from "valibot";
import { Button } from "@/components/ui/button";
import {
  Field,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  InputOTP,
  InputOTPGroup,
  InputOTPSeparator,
  InputOTPSlot,
} from "@/components/ui/input-otp";
import { Spinner } from "@/components/ui/spinner";
import type { JoinCode } from "@/lib/portal/client";
import { m } from "@/paraglide/messages.js";

const FULL_CODE = /^\s*(\d{1,4})\D+(\d{6})\s*$/;

// Join Code 输入：左侧编号（1–4 位），右侧 6 位密码。粘贴完整的 42-718305 时自动拆分。
export function JoinCodeForm({
  onSubmit,
}: {
  // 返回错误信息时在行内显示。
  onSubmit: (code: JoinCode) => Promise<string | null>;
}) {
  const [serverError, setServerError] = useState<string | null>(null);
  const nameplateRef = useRef<HTMLInputElement>(null);
  const passwordRef = useRef<HTMLInputElement>(null);
  const schema = v.object({
    nameplate: v.pipe(v.string(), v.regex(/^\d{1,4}$/, m.join_format())),
    password: v.pipe(v.string(), v.regex(/^\d{6}$/, m.join_format())),
  });
  const form = useForm({
    defaultValues: { nameplate: "", password: "" },
    validators: { onSubmit: schema },
    onSubmit: async ({ value }) => setServerError(await onSubmit(value)),
  });
  // 粘贴完整的码时，fill 与 InputOTP 的 onComplete 会先后触发提交；
  // 编号解析是一次性的，第二次请求会拿到 joinInvalid 并闪出错误。提交中忽略重复提交。
  const submit = () => {
    if (!form.state.isSubmitting) void form.handleSubmit();
  };

  // 粘贴或输入完整的码时拆分到两个输入框。
  const fill = (text: string): boolean => {
    const full = FULL_CODE.exec(text);
    if (!full) return false;
    form.setFieldValue("nameplate", full[1]!);
    form.setFieldValue("password", full[2]!);
    submit();
    return true;
  };

  return (
    <form
      noValidate
      onSubmit={(e) => {
        e.preventDefault();
        submit();
      }}
    >
      <form.Subscribe
        selector={(s) => ({
          errors: [
            ...(s.fieldMeta.nameplate?.errors ?? []),
            ...(s.fieldMeta.password?.errors ?? []),
          ],
          submitting: s.isSubmitting,
        })}
      >
        {({ errors, submitting }) => {
          const invalid = errors.length > 0 || serverError !== null;
          return (
            <FieldGroup>
              <Field data-invalid={invalid || undefined}>
                <FieldLabel htmlFor="nameplate">{m.join_title()}</FieldLabel>
                <div className="flex items-center gap-2">
                  <form.Field name="nameplate">
                    {(field) => (
                      <Input
                        ref={nameplateRef}
                        id="nameplate"
                        aria-label={m.join_nameplate()}
                        aria-invalid={invalid || undefined}
                        inputMode="numeric"
                        autoComplete="off"
                        autoFocus
                        placeholder="42"
                        className="w-20 text-center font-mono"
                        value={field.state.value}
                        onBlur={field.handleBlur}
                        onPaste={(e) => {
                          if (fill(e.clipboardData.getData("text")))
                            e.preventDefault();
                        }}
                        onChange={(e) => {
                          setServerError(null);
                          const raw = e.target.value;
                          if (fill(raw)) return;
                          const digits = raw.replace(/\D/g, "").slice(0, 4);
                          field.handleChange(digits);
                          // 输入分隔符或满 4 位后跳到密码。
                          if (
                            digits &&
                            (/\D$/.test(raw) || digits.length === 4)
                          ) {
                            passwordRef.current?.focus();
                          }
                        }}
                      />
                    )}
                  </form.Field>
                  <InputOTPSeparator />
                  <form.Field name="password">
                    {(field) => (
                      <InputOTP
                        ref={passwordRef}
                        aria-label={m.join_password()}
                        maxLength={6}
                        inputMode="numeric"
                        pattern="^\d*$"
                        value={field.state.value}
                        onChange={(value) => {
                          setServerError(null);
                          field.handleChange(value);
                        }}
                        onComplete={submit}
                        pasteTransformer={(text) => {
                          const full = FULL_CODE.exec(text);
                          if (!full) return text.replace(/\D/g, "");
                          form.setFieldValue("nameplate", full[1]!);
                          return full[2]!;
                        }}
                        onKeyDown={(e) => {
                          if (e.key === "Backspace" && !field.state.value) {
                            nameplateRef.current?.focus();
                          }
                        }}
                      >
                        <InputOTPGroup>
                          {[0, 1, 2, 3, 4, 5].map((i) => (
                            <InputOTPSlot
                              key={i}
                              index={i}
                              aria-invalid={invalid || undefined}
                            />
                          ))}
                        </InputOTPGroup>
                      </InputOTP>
                    )}
                  </form.Field>
                </div>
                <FieldError
                  errors={serverError ? [{ message: serverError }] : errors}
                />
              </Field>
              <Button
                type="submit"
                disabled={submitting}
                className="self-start"
              >
                {submitting && <Spinner />}
                {m.continue()}
              </Button>
            </FieldGroup>
          );
        }}
      </form.Subscribe>
    </form>
  );
}
