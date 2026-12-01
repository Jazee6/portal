import { AccessLevel, Capability } from "@portal/proto/common";
import { Link, useMatchRoute, useNavigate } from "@tanstack/react-router";
import {
  FolderIcon,
  type LucideIcon,
  LogOutIcon,
  MonitorIcon,
  TerminalIcon,
  WifiOffIcon,
} from "lucide-react";
import {
  type ReactNode,
  useEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { toast } from "sonner";
import { DebugSheet } from "@/components/debug-sheet";
import { DriverRequestToasts } from "@/components/desktop-view";
import { LanguageMenu } from "@/components/language-menu";
import { type Admitted, usePortal } from "@/components/portal-context";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarHeader,
  SidebarInset,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarProvider,
  SidebarTrigger,
} from "@/components/ui/sidebar";
import { Spinner } from "@/components/ui/spinner";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import { accessName, capabilityName } from "@/lib/i18n";
import { codecLabel } from "@/lib/portal/codecs";
import { desktop } from "@/lib/portal/desktop";
import { leave } from "@/lib/portal/registry";
import { m } from "@/paraglide/messages.js";

export type View = "desktop" | "shell" | "files";

export const views: { view: View; capability: Capability; icon: LucideIcon }[] =
  [
    { view: "desktop", capability: Capability.DESKTOP, icon: MonitorIcon },
    { view: "shell", capability: Capability.SHELL, icon: TerminalIcon },
    { view: "files", capability: Capability.FILES, icon: FolderIcon },
  ];

// 视图是否可用：Capability 已开放，Shell 与 Files 还需要 Full。
export function viewAvailable(
  state: Admitted,
  capability: Capability,
): boolean {
  if (!state.capabilities.includes(capability)) return false;
  return capability === Capability.DESKTOP || state.access === AccessLevel.FULL;
}

// 连接方式；观看 Desktop 时附带当前的视频编码。点击打开调试信息。
function ConnectionStatus({ state }: { state: Admitted }) {
  const { client } = usePortal();
  const store = desktop(client);
  const { codec } = useSyncExternalStore(store.subscribe, store.getSnapshot);
  const [open, setOpen] = useState(false);
  return (
    <>
      <Tooltip>
        <TooltipTrigger
          render={
            <Button variant="outline" size="xs" onClick={() => setOpen(true)} />
          }
        >
          {state.rtc !== "connected" ? (
            <>
              <Spinner />
              {state.rtc === "reconnecting"
                ? m.rtc_reconnecting()
                : m.rtc_connecting()}
            </>
          ) : (
            <>
              {state.route === "relay" ? m.route_relay() : m.route_direct()}
              {codec && ` · ${codecLabel(codec)}`}
            </>
          )}
        </TooltipTrigger>
        <TooltipContent>{m.debug_title()}</TooltipContent>
      </Tooltip>
      <DebugSheet open={open} onOpenChange={setOpen} />
    </>
  );
}

export function Workspace({ children }: { children: ReactNode }) {
  const { portalId, state } = usePortal();
  const navigate = useNavigate();
  const matchRoute = useMatchRoute();

  // Host 调整 Access Level 时提示。
  const access = useRef(state.access);
  useEffect(() => {
    if (access.current !== state.access) {
      toast.info(m.access_changed({ level: accessName(state.access) }));
      access.current = state.access;
    }
  }, [state.access]);

  const current = views.find((v) =>
    matchRoute({ to: `/p/$portalId/${v.view}`, params: { portalId } }),
  );

  return (
    <SidebarProvider className="h-svh">
      <Sidebar collapsible="icon">
        <SidebarHeader>
          <SidebarMenu>
            <SidebarMenuItem>
              <SidebarMenuButton size="lg" className="font-semibold">
                {m.app_name()}
              </SidebarMenuButton>
            </SidebarMenuItem>
          </SidebarMenu>
        </SidebarHeader>
        <SidebarContent>
          <SidebarGroup>
            <SidebarGroupContent>
              <SidebarMenu>
                {views.map(({ view, capability, icon: Icon }) => (
                  <SidebarMenuItem key={view}>
                    <SidebarMenuButton
                      isActive={current?.view === view}
                      tooltip={capabilityName(capability)}
                      className={
                        viewAvailable(state, capability)
                          ? undefined
                          : "opacity-50"
                      }
                      render={
                        <Link
                          to={`/p/$portalId/${view}`}
                          params={{ portalId }}
                        />
                      }
                    >
                      <Icon />
                      <span>{capabilityName(capability)}</span>
                    </SidebarMenuButton>
                  </SidebarMenuItem>
                ))}
              </SidebarMenu>
            </SidebarGroupContent>
          </SidebarGroup>
        </SidebarContent>
        <SidebarFooter>
          <SidebarMenu>
            <SidebarMenuItem>
              <SidebarMenuButton
                tooltip={m.leave()}
                onClick={() => {
                  leave(portalId);
                  void navigate({ to: "/" });
                }}
              >
                <LogOutIcon />
                <span>{m.leave()}</span>
              </SidebarMenuButton>
            </SidebarMenuItem>
          </SidebarMenu>
        </SidebarFooter>
      </Sidebar>
      <SidebarInset className="min-h-0">
        <header className="flex h-14 shrink-0 items-center gap-2 border-b px-3">
          <SidebarTrigger />
          <h1 className="font-medium">
            {current ? capabilityName(current.capability) : null}
          </h1>
          <div className="ml-auto flex items-center gap-2">
            <ConnectionStatus state={state} />
            <Badge variant="secondary">{accessName(state.access)}</Badge>
            <LanguageMenu />
          </div>
        </header>
        {state.rtc === "reconnecting" && (
          <div className="p-3 pb-0">
            <Alert>
              <WifiOffIcon />
              <AlertDescription>{m.reconnecting_alert()}</AlertDescription>
            </Alert>
          </div>
        )}
        <div className="flex min-h-0 flex-1 flex-col">{children}</div>
        <DriverRequestToasts />
      </SidebarInset>
    </SidebarProvider>
  );
}

// 尚未实现或不可用的视图。
export function ViewPlaceholder({ capability }: { capability: Capability }) {
  const { state } = usePortal();
  const name = capabilityName(capability);
  const view = views.find((v) => v.capability === capability)!;
  const Icon = view.icon;
  let title = m.view_coming({ capability: name });
  let description = m.view_coming_description();
  if (!state.capabilities.includes(capability)) {
    title = m.view_disabled({ capability: name });
    description = m.view_disabled_description();
  } else if (!viewAvailable(state, capability)) {
    title = m.view_needs_full({ capability: name });
    description = m.view_needs_full_description();
  }
  return (
    <div className="flex flex-1 items-center justify-center p-6">
      <Empty>
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <Icon />
          </EmptyMedia>
          <EmptyTitle>{title}</EmptyTitle>
          <EmptyDescription>{description}</EmptyDescription>
        </EmptyHeader>
      </Empty>
    </div>
  );
}
