import { SettingsIcon } from "lucide-react";
import { lazy, Suspense, useSyncExternalStore } from "react";
import { Button } from "@/components/ui/button";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import { m } from "@/paraglide/messages.js";

export type SettingsSection = "general" | "desktop" | "shell";

const SettingsDialog = lazy(() => import("@/components/settings-dialog"));

let state: { open: boolean; section: SettingsSection } = {
  open: false,
  section: "general",
};
const listeners = new Set<() => void>();

function set(next: typeof state) {
  state = next;
  for (const l of listeners) l();
}

export function openSettings(section: SettingsSection = "general") {
  set({ open: true, section });
}

function subscribe(l: () => void) {
  listeners.add(l);
  return () => listeners.delete(l);
}

// 每个页面布局挂一个。在工作区里挂在 PortalContext 之下，才有 Desktop 的设置。
export function Settings() {
  const { open, section } = useSyncExternalStore(subscribe, () => state);
  return (
    <Suspense>
      {open && (
        <SettingsDialog
          section={section}
          onSection={(s) => set({ open: true, section: s })}
          onClose={() => set({ open: false, section })}
        />
      )}
    </Suspense>
  );
}

export function SettingsButton() {
  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <Button
            variant="ghost"
            size="icon"
            aria-label={m.settings()}
            onClick={() => openSettings()}
          />
        }
      >
        <SettingsIcon />
      </TooltipTrigger>
      <TooltipContent>{m.settings()}</TooltipContent>
    </Tooltip>
  );
}
