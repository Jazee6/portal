import { createFileRoute, Outlet } from "@tanstack/react-router";
import { useEffect, useMemo, useState } from "react";
import { Approval, Closed, Connecting } from "@/components/entry";
import { NameForm } from "@/components/name-form";
import { CenteredPage } from "@/components/page";
import { PortalContext } from "@/components/portal-context";
import { Workspace } from "@/components/workspace";
import { usePortalState } from "@/hooks/use-portal";
import { getClient, retain } from "@/lib/portal/registry";
import * as storage from "@/lib/portal/storage";

export const Route = createFileRoute("/p/$portalId")({ component: PortalPage });

// 进入流程：显示名 →（Approval）→ 工作区。
function PortalPage() {
  const { portalId } = Route.useParams();
  const client = useMemo(() => getClient(portalId), [portalId]);
  // 离开这个页面（后退、改地址、“返回首页”）时释放连接、worker 与全局监听。
  useEffect(() => retain(portalId), [portalId]);
  // 已在这个页面时粘贴 Rotation 后的新链接只触发 hashchange：取出 portalKey，从地址栏清掉。
  const [, refresh] = useState(0);
  useEffect(() => {
    const onHash = () => {
      const taken = storage.takeFragment(portalId);
      refresh((n) => n + 1);
      // 停在结束页（如“链接已失效”）时粘贴了新链接：直接用它重新进入。
      if (!taken || client.getState().phase !== "closed") return;
      const name =
        storage.lastDisplayName() || storage.load(portalId)?.displayName;
      if (name) client.enter(name);
    };
    window.addEventListener("hashchange", onHash);
    return () => window.removeEventListener("hashchange", onHash);
  }, [portalId, client]);
  const state = usePortalState(client);
  // 每次渲染重新读取：PortalClient 会更新 sessionStorage。
  const stored = storage.load(portalId);

  // 填过显示名（这个标签页里，或以前在这个浏览器里）就直接用它进入，从没填过才显示表单。
  // 刷新页面时同样走这里：enter 会带上本标签页保存的 resumeToken 续连。
  const knownName = stored
    ? storage.lastDisplayName() || (stored.displayName ?? "")
    : "";
  const autoName = state.phase === "idle" ? knownName : "";
  useEffect(() => {
    // StrictMode 下 effect 会执行两次，只在尚未开始时进入。
    if (autoName && client.getState().phase === "idle") client.enter(autoName);
  }, [client, autoName]);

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
      ) : autoName ? (
        <Connecting hostOnline />
      ) : (
        <NameForm onSubmit={(name) => client.enter(name)} />
      );
      break;
    case "connecting":
      content = <Connecting hostOnline={state.hostOnline} />;
      break;
    case "approval":
      content = <Approval {...state} />;
      break;
    case "closed": {
      const retryName =
        stored && (storage.lastDisplayName() || stored.displayName);
      content = (
        <Closed
          reason={state.reason}
          hostVersion={state.hostVersion}
          onRetry={retryName ? () => client.enter(retryName) : undefined}
        />
      );
    }
  }
  return <CenteredPage>{content}</CenteredPage>;
}
