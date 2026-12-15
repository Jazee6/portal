import { ErrorCode } from "@portal/proto/common";
import type { ShellSession } from "@portal/proto/control";
import { PlusIcon, TerminalIcon, XIcon } from "lucide-react";
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { toast } from "sonner";
import { usePortal } from "@/components/portal-context";
import { lastSize, ShellTerminal } from "@/components/shell-terminal";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/ui/spinner";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import { ShellError, shellSessions } from "@/lib/portal/shell";
import { m } from "@/paraglide/messages.js";

function errorMessage(e: unknown): string {
  if (e instanceof ShellError) {
    if (e.code === ErrorCode.PERMISSION_DENIED) return m.shell_permission();
    if (e.code === ErrorCode.NOT_FOUND) return m.shell_not_found();
  }
  return m.shell_request_failed();
}

// 显示名：同一种 shell 按创建顺序编号。
function sessionLabel(sessions: ShellSession[], s: ShellSession): string {
  const same = sessions.filter((x) => x.shell === s.shell);
  return same.length > 1 ? `${s.shell} ${same.indexOf(s) + 1}` : s.shell;
}

export function ShellView({
  selectedId,
  onSelect,
}: {
  selectedId: string | undefined;
  onSelect: (id: string | undefined) => void;
}) {
  const { client, state } = usePortal();
  const store = shellSessions(client);
  const { loaded, failed, sessions } = useSyncExternalStore(
    store.subscribe,
    store.getSnapshot,
  );
  const [creating, setCreating] = useState(false);
  const [ending, setEnding] = useState(false);
  // 要结束的会话 id：弹窗打开期间它自己退出时，不能改去结束新选中的那个。
  const [confirmEndId, setConfirmEndId] = useState<string | null>(null);
  const connected = state.rtc === "connected";

  const selected =
    sessions.find((s) => s.id === selectedId) ?? sessions[0] ?? undefined;

  // 选中的会话不存在（已结束或链接过期）时改选第一个。
  useEffect(() => {
    if (loaded && selected?.id !== selectedId) onSelect(selected?.id);
  }, [loaded, selected?.id, selectedId, onSelect]);

  const selectedRef = useRef(selected?.id);
  useEffect(() => {
    selectedRef.current = selected?.id;
  }, [selected?.id]);
  useEffect(
    () =>
      store.onExit((id, exitCode) => {
        if (id === selectedRef.current) {
          toast.info(m.shell_exited({ code: exitCode }));
        }
      }),
    [store],
  );

  const create = async () => {
    setCreating(true);
    try {
      const s = await store.create(lastSize.cols, lastSize.rows);
      onSelect(s.id);
    } catch (e) {
      toast.error(errorMessage(e));
    } finally {
      setCreating(false);
    }
  };

  const confirmTarget = sessions.find((s) => s.id === confirmEndId);
  // 目标会话已经不在了：关掉弹窗。
  useEffect(() => {
    if (confirmEndId && !confirmTarget) setConfirmEndId(null);
  }, [confirmEndId, confirmTarget]);

  const end = async () => {
    if (!confirmTarget) return;
    setEnding(true);
    try {
      await store.end(confirmTarget.id);
      setConfirmEndId(null);
    } catch (e) {
      toast.error(errorMessage(e));
    } finally {
      setEnding(false);
    }
  };

  if (!loaded && failed) {
    return (
      <div className="flex flex-1 items-center justify-center p-6">
        <Empty>
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <TerminalIcon />
            </EmptyMedia>
            <EmptyTitle>{m.shell_load_failed()}</EmptyTitle>
            <EmptyDescription>{m.shell_request_failed()}</EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            <Button onClick={() => void store.refresh()} disabled={!connected}>
              {m.retry()}
            </Button>
          </EmptyContent>
        </Empty>
      </div>
    );
  }

  if (!loaded) {
    return (
      <div className="flex flex-1 flex-col gap-3 p-3">
        <Skeleton className="h-8 w-48" />
        <Skeleton className="flex-1" />
      </div>
    );
  }

  if (!selected) {
    return (
      <div className="flex flex-1 items-center justify-center p-6">
        <Empty>
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <TerminalIcon />
            </EmptyMedia>
            <EmptyTitle>{m.shell_empty()}</EmptyTitle>
            <EmptyDescription>{m.shell_empty_description()}</EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            <Button onClick={create} disabled={creating || !connected}>
              {creating ? <Spinner /> : <PlusIcon />}
              {m.shell_new()}
            </Button>
          </EmptyContent>
        </Empty>
      </div>
    );
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex h-12 shrink-0 items-center gap-2 border-b px-3">
        <Tabs
          value={selected.id}
          onValueChange={(v) => onSelect(String(v))}
          className="min-w-0 overflow-x-auto"
        >
          <TabsList variant="line">
            {sessions.map((s) => (
              <TabsTrigger key={s.id} value={s.id}>
                {sessionLabel(sessions, s)}
              </TabsTrigger>
            ))}
          </TabsList>
        </Tabs>
        <Tooltip>
          <TooltipTrigger
            render={
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={m.shell_new()}
                onClick={create}
                disabled={creating || !connected}
              />
            }
          >
            {creating ? <Spinner /> : <PlusIcon />}
          </TooltipTrigger>
          <TooltipContent>{m.shell_new()}</TooltipContent>
        </Tooltip>
        <Tooltip>
          <TooltipTrigger
            render={
              <Button
                variant="ghost"
                size="icon-sm"
                className="ml-auto"
                aria-label={m.shell_end()}
                onClick={() => setConfirmEndId(selected.id)}
                disabled={!connected}
              />
            }
          >
            <XIcon />
          </TooltipTrigger>
          <TooltipContent>{m.shell_end()}</TooltipContent>
        </Tooltip>
      </div>
      <ShellTerminal key={selected.id} session={selected} />
      <AlertDialog
        open={!!confirmTarget}
        onOpenChange={(open) => {
          if (!open) setConfirmEndId(null);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {m.shell_end_title({
                name: sessionLabel(sessions, confirmTarget ?? selected),
              })}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {m.shell_end_description()}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{m.cancel()}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              onClick={end}
              disabled={ending}
            >
              {ending && <Spinner />}
              {m.shell_end_confirm()}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
