import { ErrorCode } from "@portal/proto/common";
import { DownloadIcon, RotateCwIcon, UploadIcon, XIcon } from "lucide-react";
import { useState, useSyncExternalStore } from "react";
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
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemGroup,
  ItemMedia,
  ItemTitle,
} from "@/components/ui/item";
import { Progress } from "@/components/ui/progress";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import { errorText, formatBytes } from "@/lib/files-format";
import type { Transfer, Transfers } from "@/lib/portal/transfers";
import { m } from "@/paraglide/messages.js";

function statusText(t: Transfer): string {
  switch (t.status) {
    case "queued":
      return m.transfer_queued();
    case "waiting":
      return m.transfer_waiting();
    case "done":
      return t.size === null ? formatBytes(t.bytes) : m.transfer_done();
    case "cancelled":
      return m.transfer_cancelled();
    case "failed":
      return errorText(t.error);
    case "running":
      return t.size === null
        ? formatBytes(t.bytes)
        : `${formatBytes(t.bytes)} / ${formatBytes(t.size)}`;
  }
}

function IconButton({
  label,
  onClick,
  children,
}: {
  label: string;
  onClick: () => void;
  children: React.ReactNode;
}) {
  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={label}
            onClick={onClick}
          />
        }
      >
        {children}
      </TooltipTrigger>
      <TooltipContent>{label}</TooltipContent>
    </Tooltip>
  );
}

// 传输队列：进行中的显示进度，失败的可以重试（目标已存在时可以替换）。
export function TransferList({ store }: { store: Transfers }) {
  const list = useSyncExternalStore(store.subscribe, store.getSnapshot);
  // 覆盖 Host 上已有的文件前先确认；任务不再处于“已存在”失败时对话框随之关闭。
  const [replacingId, setReplacingId] = useState<number | null>(null);
  const replacing = list.find(
    (t) =>
      t.id === replacingId &&
      t.status === "failed" &&
      t.error === ErrorCode.ALREADY_EXISTS,
  );
  if (!list.length) return null;
  const finished = list.some(
    (t) => !["queued", "running", "waiting"].includes(t.status),
  );
  return (
    <section className="flex max-h-72 shrink-0 flex-col border-t">
      <div className="flex h-10 shrink-0 items-center gap-2 px-3">
        <h2 className="text-sm font-medium">{m.transfers_title()}</h2>
        {finished && (
          <Button
            variant="ghost"
            size="sm"
            className="ml-auto"
            onClick={() => store.clear()}
          >
            {m.transfers_clear()}
          </Button>
        )}
      </div>
      <ItemGroup className="overflow-y-auto px-3 pb-3">
        {list.toReversed().map((t) => {
          const active =
            t.status === "queued" ||
            t.status === "running" ||
            t.status === "waiting";
          const Icon = t.kind === "upload" ? UploadIcon : DownloadIcon;
          return (
            <Item key={t.id} size="sm">
              <ItemMedia variant="icon">
                <Icon
                  aria-label={
                    t.kind === "upload"
                      ? m.transfer_upload()
                      : m.transfer_download()
                  }
                />
              </ItemMedia>
              <ItemContent className="min-w-0">
                <ItemTitle className="w-full truncate" title={t.path}>
                  {t.name}
                </ItemTitle>
                {t.status === "running" && (
                  <Progress
                    value={
                      t.size
                        ? Math.min(100, (t.bytes / t.size) * 100)
                        : t.size === 0
                          ? 100
                          : null
                    }
                    // 总大小未知（目录 zip）：整条闪动表示进行中。
                    className="[&_[data-slot=progress-indicator][data-indeterminate]]:w-full [&_[data-slot=progress-indicator][data-indeterminate]]:animate-pulse"
                    aria-label={t.name}
                  />
                )}
                <ItemDescription className="tabular-nums">
                  {statusText(t)}
                </ItemDescription>
              </ItemContent>
              <ItemActions>
                {t.status === "failed" &&
                  t.kind === "upload" &&
                  t.error === ErrorCode.ALREADY_EXISTS && (
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() => setReplacingId(t.id)}
                    >
                      {m.transfer_replace()}
                    </Button>
                  )}
                {t.status === "failed" &&
                  t.error !== ErrorCode.ALREADY_EXISTS && (
                    <IconButton
                      label={m.transfer_retry()}
                      onClick={() => store.retry(t.id)}
                    >
                      <RotateCwIcon />
                    </IconButton>
                  )}
                {active && (
                  <IconButton
                    label={m.transfer_cancel()}
                    onClick={() => store.cancel(t.id)}
                  >
                    <XIcon />
                  </IconButton>
                )}
              </ItemActions>
            </Item>
          );
        })}
      </ItemGroup>
      <AlertDialog
        open={replacing !== undefined}
        onOpenChange={(o) => !o && setReplacingId(null)}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {m.transfer_replace_title({ name: replacing?.name ?? "" })}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {m.transfer_replace_description()}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{m.cancel()}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              onClick={() => {
                if (replacing) store.retry(replacing.id, true);
                setReplacingId(null);
              }}
            >
              {m.transfer_replace()}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </section>
  );
}
