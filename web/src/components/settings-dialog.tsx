import { Capability } from "@portal/proto/common";
import { useForm } from "@tanstack/react-form";
import {
  type LucideIcon,
  MonitorIcon,
  SlidersHorizontalIcon,
  TerminalIcon,
} from "lucide-react";
import { type CSSProperties, useContext, useRef } from "react";
import * as v from "valibot";
import { PortalContext } from "@/components/portal-context";
import { SettingSelect } from "@/components/setting-select";
import type { SettingsSection } from "@/components/settings";
import { DesktopSettings } from "@/components/settings-desktop";
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog";
import {
  Drawer,
  DrawerContent,
  DrawerHeader,
  DrawerTitle,
} from "@/components/ui/drawer";
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Sidebar,
  SidebarContent,
  SidebarGroup,
  SidebarGroupContent,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarProvider,
} from "@/components/ui/sidebar";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { useIsMobile } from "@/hooks/use-mobile";
import {
  TERMINAL_FONT_SIZES,
  terminalFontSizePreference,
  type Theme,
  themePreference,
  usePreference,
} from "@/lib/preferences";
import { lastDisplayName, rememberDisplayName } from "@/lib/portal/storage";
import { m } from "@/paraglide/messages.js";
import { getLocale, type Locale, setLocale } from "@/paraglide/runtime.js";

const sections: {
  id: SettingsSection;
  label: () => string;
  icon: LucideIcon;
}[] = [
  { id: "general", label: m.settings_general, icon: SlidersHorizontalIcon },
  { id: "desktop", label: m.capability_desktop, icon: MonitorIcon },
  { id: "shell", label: m.capability_shell, icon: TerminalIcon },
];

// 设置。桌面端为带侧边栏的 Dialog，移动端为 Drawer。没有保存按钮，改动立即生效。
export default function SettingsDialog({
  section,
  onSection,
  onClose,
}: {
  section: SettingsSection;
  onSection: (section: SettingsSection) => void;
  onClose: () => void;
}) {
  const mobile = useIsMobile();
  const portal = useContext(PortalContext);
  const currentRef = useRef<HTMLButtonElement>(null);
  // Desktop 的设置大多属于这次连接，没进入 Portal 或没开放 Desktop 时不显示。
  const shown = sections.filter(
    (s) =>
      s.id !== "desktop" ||
      portal?.state.capabilities.includes(Capability.DESKTOP),
  );
  const current = shown.find((s) => s.id === section) ?? shown[0]!;
  const onOpenChange = (open: boolean) => {
    if (!open) onClose();
  };
  const body =
    current.id === "desktop" ? (
      <DesktopSettings />
    ) : current.id === "shell" ? (
      <ShellSettings />
    ) : (
      <GeneralSettings />
    );

  if (mobile) {
    return (
      <Drawer open onOpenChange={onOpenChange}>
        <DrawerContent>
          <DrawerHeader>
            <DrawerTitle>{m.settings()}</DrawerTitle>
          </DrawerHeader>
          <Tabs
            value={current.id}
            onValueChange={(s) => onSection(s as SettingsSection)}
            className="p-4"
          >
            <TabsList className="w-full">
              {shown.map((s) => (
                <TabsTrigger key={s.id} value={s.id}>
                  {s.label()}
                </TabsTrigger>
              ))}
            </TabsList>
          </Tabs>
          {/* 高度固定，切换分类时抽屉不跳动。 */}
          <div className="h-[60dvh] overflow-y-auto px-4 pb-6">{body}</div>
        </DrawerContent>
      </Drawer>
    );
  }
  return (
    <Dialog open onOpenChange={onOpenChange}>
      <DialogContent
        initialFocus={currentRef}
        className="h-[min(36rem,85svh)] overflow-hidden p-0 sm:max-w-3xl"
      >
        <SidebarProvider
          className="min-h-0"
          style={{ "--sidebar-width": "12rem" } as CSSProperties}
        >
          <Sidebar collapsible="none" className="border-r">
            <SidebarHeader className="px-5 pt-5">
              <DialogTitle>{m.settings()}</DialogTitle>
            </SidebarHeader>
            <SidebarContent>
              <SidebarGroup>
                <SidebarGroupContent>
                  <SidebarMenu>
                    {shown.map(({ id, label, icon: Icon }) => (
                      <SidebarMenuItem key={id}>
                        <SidebarMenuButton
                          ref={id === current.id ? currentRef : undefined}
                          isActive={id === current.id}
                          onClick={() => onSection(id)}
                        >
                          <Icon />
                          <span>{label()}</span>
                        </SidebarMenuButton>
                      </SidebarMenuItem>
                    ))}
                  </SidebarMenu>
                </SidebarGroupContent>
              </SidebarGroup>
            </SidebarContent>
          </Sidebar>
          <section className="flex min-w-0 flex-1 flex-col">
            <h2 className="px-6 pt-5 pb-4 text-base leading-none font-medium">
              {current.label()}
            </h2>
            <div className="min-h-0 flex-1 overflow-y-auto px-6 pt-2 pb-6">
              {body}
            </div>
          </section>
        </SidebarProvider>
      </DialogContent>
    </Dialog>
  );
}

const languages: Record<Locale, string> = { en: "English", zh: "中文" };

function GeneralSettings() {
  const theme = usePreference(themePreference);
  return (
    <FieldGroup>
      {/* 切换语言会重新加载页面；已进入的 Portal 凭 resumeToken 自动续连。 */}
      <SettingSelect
        label={m.language()}
        value={getLocale()}
        onChange={(l) => void setLocale(l)}
        options={Object.entries(languages) as [Locale, string][]}
      />
      <SettingSelect<Theme>
        label={m.settings_theme()}
        value={theme}
        onChange={themePreference.set}
        options={[
          ["system", m.settings_theme_system()],
          ["light", m.settings_theme_light()],
          ["dark", m.settings_theme_dark()],
        ]}
      />
      <DisplayNameField />
    </FieldGroup>
  );
}

// 失焦或回车时保存。
function DisplayNameField() {
  const form = useForm({
    defaultValues: { name: lastDisplayName() },
    validators: {
      onSubmit: v.object({
        name: v.pipe(
          v.string(),
          v.trim(),
          v.minLength(1, m.name_required()),
          v.maxLength(64, m.name_too_long()),
        ),
      }),
    },
    onSubmit: ({ value }) => rememberDisplayName(value.name.trim()),
  });
  return (
    <form
      noValidate
      onSubmit={(e) => {
        e.preventDefault();
        void form.handleSubmit();
      }}
    >
      <form.Field name="name">
        {(field) => {
          const invalid = field.state.meta.errors.length > 0;
          return (
            <Field data-invalid={invalid || undefined}>
              <FieldLabel htmlFor="settings-name">{m.name_title()}</FieldLabel>
              <Input
                id="settings-name"
                autoComplete="nickname"
                aria-invalid={invalid || undefined}
                value={field.state.value}
                onChange={(e) => field.handleChange(e.target.value)}
                onBlur={() => {
                  field.handleBlur();
                  // 只是经过、没改过的空输入框不报错。
                  if (field.state.meta.isDirty) void form.handleSubmit();
                }}
              />
              <FieldDescription>
                {m.settings_name_description()}
              </FieldDescription>
              <FieldError errors={field.state.meta.errors} />
            </Field>
          );
        }}
      </form.Field>
    </form>
  );
}

function ShellSettings() {
  const size = usePreference(terminalFontSizePreference);
  return (
    <FieldGroup>
      <SettingSelect
        label={m.settings_font_size()}
        value={String(size)}
        onChange={(s) => terminalFontSizePreference.set(Number(s))}
        options={TERMINAL_FONT_SIZES.map((n) => [String(n), `${n} px`])}
      />
    </FieldGroup>
  );
}
