import { useForm } from "@tanstack/react-form";
import * as v from "valibot";
import { useState } from "react";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import {
  Drawer,
  DrawerContent,
  DrawerFooter,
  DrawerHeader,
  DrawerTitle,
} from "@/components/ui/drawer";
import {
  Field,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
import { useIsMobile } from "@/hooks/use-mobile";
import { m } from "@/paraglide/messages.js";

// 文件名：不能为空、不能包含路径分隔符，也不能是 . 或 ..。
const nameSchema = v.object({
  name: v.pipe(
    v.string(),
    v.trim(),
    v.minLength(1, () => m.files_name_required()),
    v.check(
      (s) => !/[/\\]/.test(s) && s !== "." && s !== "..",
      () => m.files_name_invalid(),
    ),
  ),
});

// 新建文件夹与重命名。桌面端为 Dialog，移动端为 Drawer。
// onSubmit 抛出的错误（已翻译的文本）显示在输入框下方。
export function NameDialog({
  open,
  onOpenChange,
  title,
  defaultName,
  confirm,
  onSubmit,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  defaultName: string;
  confirm: string;
  onSubmit: (name: string) => Promise<void>;
}) {
  const mobile = useIsMobile();
  const body = open ? (
    <NameForm
      defaultName={defaultName}
      confirm={confirm}
      onSubmit={onSubmit}
      mobile={mobile}
    />
  ) : null;
  if (mobile) {
    return (
      <Drawer open={open} onOpenChange={onOpenChange}>
        <DrawerContent>
          <DrawerHeader>
            <DrawerTitle>{title}</DrawerTitle>
          </DrawerHeader>
          {body}
        </DrawerContent>
      </Drawer>
    );
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
        </DialogHeader>
        {body}
      </DialogContent>
    </Dialog>
  );
}

function NameForm({
  defaultName,
  confirm,
  onSubmit,
  mobile,
}: {
  defaultName: string;
  confirm: string;
  onSubmit: (name: string) => Promise<void>;
  mobile: boolean;
}) {
  const [failed, setFailed] = useState<string | null>(null);
  const form = useForm({
    defaultValues: { name: defaultName },
    validators: { onSubmit: nameSchema },
    onSubmit: async ({ value }) => {
      setFailed(null);
      try {
        await onSubmit(value.name.trim());
      } catch (e) {
        setFailed(e instanceof Error ? e.message : String(e));
      }
    },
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
            const errors = failed
              ? [...field.state.meta.errors, { message: failed }]
              : field.state.meta.errors;
            const invalid = errors.length > 0;
            return (
              <Field
                data-invalid={invalid || undefined}
                className={mobile ? "px-4" : undefined}
              >
                <FieldLabel htmlFor={field.name}>{m.files_name()}</FieldLabel>
                <Input
                  id={field.name}
                  autoFocus
                  autoComplete="off"
                  aria-invalid={invalid || undefined}
                  value={field.state.value}
                  onFocus={(e) => {
                    // 重命名时默认只选中扩展名之前的部分。
                    const dot = e.target.value.lastIndexOf(".");
                    e.target.setSelectionRange(
                      0,
                      dot > 0 ? dot : e.target.value.length,
                    );
                  }}
                  onBlur={field.handleBlur}
                  onChange={(e) => {
                    setFailed(null);
                    field.handleChange(e.target.value);
                  }}
                />
                <FieldError errors={errors} />
              </Field>
            );
          }}
        </form.Field>
        <form.Subscribe selector={(s) => s.isSubmitting}>
          {(submitting) => {
            const Footer = mobile ? DrawerFooter : DialogFooter;
            return (
              <Footer>
                <Button type="submit" disabled={submitting}>
                  {submitting && <Spinner />}
                  {confirm}
                </Button>
              </Footer>
            );
          }}
        </form.Subscribe>
      </FieldGroup>
    </form>
  );
}
