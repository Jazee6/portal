import { createFileRoute, Outlet } from "@tanstack/react-router";
import { useEffect, useMemo } from "react";
import { Approval, Closed, Connecting } from "@/components/entry";
import { NameForm } from "@/components/name-form";
import { CenteredPage } from "@/components/page";
import { PortalContext } from "@/components/portal-context";
import { Workspace } from "@/components/workspace";
import { usePortalState } from "@/hooks/use-portal";
import { getClient } from "@/lib/portal/registry";
import * as storage from "@/lib/portal/storage";

export const Route = createFileRoute("/p/$portalId")({ component: PortalPage });

// 进入流程：显示名 →（Approval）→ 工作区。
function PortalPage() {
  const { portalId } = Route.useParams();
  const client = useMemo(() => getClient(portalId), [portalId]);
  const state = usePortalState(client);
  // 每次渲染重新读取：PortalClient 会更新 sessionStorage。
  const stored = storage.load(portalId);

  // 刷新页面：凭本标签页保存的 resumeToken 自动续连。
  const resume =
    state.phase === "idle" && stored?.resumeToken && stored.displayName;
  useEffect(() => {
    // StrictMode 下 effect 会执行两次，只在尚未开始时进入。
    if (resume && client.getState().phase === "idle") client.enter(resume);
  }, [client, resume]);

  if (state.phase === "admitted") {
    return (
      <PortalContext value={{ portalId, client, state }}>
        <Workspace>
          <Outlet />
        </Workspace>
      </PortalContext>
    );
  }

  let content;
  switch (state.phase) {
    case "idle":
      content = !stored ? (
        <Closed reason="linkInvalid" />
      ) : resume ? (
        <Connecting hostOnline />
      ) : (
        <NameForm
          defaultName={stored.displayName ?? storage.lastDisplayName()}
          onSubmit={(name) => client.enter(name)}
        />
      );
      break;
    case "connecting":
      content = <Connecting hostOnline={state.hostOnline} />;
      break;
    case "approval":
      content = <Approval {...state} />;
      break;
    case "closed":
      content = (
        <Closed
          reason={state.reason}
          hostVersion={state.hostVersion}
          onRetry={
            stored
              ? () =>
                  client.enter(stored.displayName ?? storage.lastDisplayName())
              : undefined
          }
        />
      );
  }
  return <CenteredPage>{content}</CenteredPage>;
}
