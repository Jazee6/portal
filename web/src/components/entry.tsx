import { useNavigate } from "@tanstack/react-router";
import {
  BanIcon,
  ClockIcon,
  LinkIcon,
  LogOutIcon,
  RefreshCwIcon,
  ShieldCheckIcon,
  UnplugIcon,
} from "lucide-react";
import { type ReactNode, useEffect, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import { Spinner } from "@/components/ui/spinner";
import type { CloseReason } from "@/lib/portal/client";
import { m } from "@/paraglide/messages.js";

export function Connecting({ hostOnline }: { hostOnline: boolean }) {
  return (
    <Empty>
      <EmptyHeader>
        <EmptyMedia>
          <Spinner className="size-6" />
        </EmptyMedia>
        <EmptyTitle>{m.connecting()}</EmptyTitle>
      </EmptyHeader>
      {!hostOnline && (
        <EmptyContent>
          <Alert>
            <ClockIcon />
            <AlertDescription>{m.host_offline()}</AlertDescription>
          </Alert>
        </EmptyContent>
      )}
    </Empty>
  );
}

export function Approval({
  verificationCode,
  timeoutSeconds,
}: {
  verificationCode: string;
  timeoutSeconds: number;
}) {
  const [remaining, setRemaining] = useState(timeoutSeconds);
  useEffect(() => {
    const deadline = Date.now() + timeoutSeconds * 1000;
    const id = setInterval(
      () =>
        setRemaining(Math.max(0, Math.ceil((deadline - Date.now()) / 1000))),
      500,
    );
    return () => clearInterval(id);
  }, [timeoutSeconds]);
  return (
    <Empty>
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <ShieldCheckIcon />
        </EmptyMedia>
        <EmptyTitle>{m.approval_title()}</EmptyTitle>
        <EmptyDescription>{m.approval_description()}</EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <p
          className="font-mono text-4xl font-semibold tracking-[0.3em] tabular-nums"
          aria-live="polite"
        >
          {verificationCode}
        </p>
        <p className="text-sm text-muted-foreground tabular-nums">
          {m.approval_remaining({ seconds: remaining })}
        </p>
      </EmptyContent>
    </Empty>
  );
}

const texts: Record<
  CloseReason,
  [() => string, (p: { version: string }) => string]
> = {
  linkInvalid: [m.closed_linkInvalid, m.closed_linkInvalid_description],
  linkRotated: [m.closed_linkRotated, m.closed_linkRotated_description],
  resumeInvalid: [m.closed_resumeInvalid, m.closed_resumeInvalid_description],
  superseded: [m.closed_superseded, m.closed_superseded_description],
  hostOutdated: [m.closed_hostOutdated, m.closed_hostOutdated_description],
  webOutdated: [m.closed_webOutdated, m.closed_webOutdated_description],
  approvalDenied: [
    m.closed_approvalDenied,
    m.closed_approvalDenied_description,
  ],
  approvalTimeout: [
    m.closed_approvalTimeout,
    m.closed_approvalTimeout_description,
  ],
  kicked: [m.closed_kicked, m.closed_kicked_description],
  portalClosed: [m.closed_portalClosed, m.closed_portalClosed_description],
  hostLost: [m.closed_hostLost, m.closed_hostLost_description],
  portalNotFound: [
    m.closed_portalNotFound,
    m.closed_portalNotFound_description,
  ],
  portalBusy: [m.closed_portalBusy, m.closed_portalBusy_description],
  rateLimited: [m.closed_rateLimited, m.closed_rateLimited_description],
  joinInvalid: [m.closed_joinInvalid, m.closed_joinInvalid_description],
  joinPaused: [m.closed_joinPaused, m.closed_joinPaused_description],
  joinWrong: [m.closed_joinWrong, m.closed_joinWrong_description],
  network: [m.closed_network, m.closed_network_description],
  connectionLost: [
    m.closed_connectionLost,
    m.closed_connectionLost_description,
  ],
  turnQuota: [m.closed_turnQuota, m.closed_turnQuota_description],
};

const icons: Partial<Record<CloseReason, ReactNode>> = {
  linkInvalid: <LinkIcon />,
  linkRotated: <LinkIcon />,
  approvalDenied: <BanIcon />,
  approvalTimeout: <ClockIcon />,
  kicked: <LogOutIcon />,
  webOutdated: <RefreshCwIcon />,
};

// 可以原地重试的原因（凭本标签页保存的 portalKey 重新进入）。
const retryable = new Set<CloseReason>([
  // Host 不回复 Hello，多半是链接有误，也可能是 Host 一时没响应。
  "linkInvalid",
  "superseded",
  "network",
  "connectionLost",
  "portalBusy",
  "rateLimited",
  "approvalTimeout",
  "resumeInvalid",
]);

export function Closed({
  reason,
  hostVersion,
  onRetry,
}: {
  reason: CloseReason;
  hostVersion?: string;
  // 没有可用的 portalKey（如 Join Code 失败）时为空。
  onRetry?: () => void;
}) {
  const navigate = useNavigate();
  const [title, description] = texts[reason];
  let action: ReactNode = null;
  if (reason === "webOutdated") {
    action = <Button onClick={() => location.reload()}>{m.reload()}</Button>;
  } else if (onRetry && retryable.has(reason)) {
    action = (
      <Button onClick={onRetry}>
        {reason === "resumeInvalid"
          ? m.enter_again()
          : reason === "superseded"
            ? m.continue_here()
            : m.retry()}
      </Button>
    );
  }
  return (
    <Empty>
      <EmptyHeader>
        <EmptyMedia variant="icon">
          {icons[reason] ?? <UnplugIcon />}
        </EmptyMedia>
        <EmptyTitle>{title()}</EmptyTitle>
        <EmptyDescription>
          {description({ version: hostVersion ?? "?" })}
        </EmptyDescription>
      </EmptyHeader>
      <EmptyContent className="flex-row justify-center">
        {action}
        <Button variant="ghost" onClick={() => void navigate({ to: "/" })}>
          {m.home()}
        </Button>
      </EmptyContent>
    </Empty>
  );
}
