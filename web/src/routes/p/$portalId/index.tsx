import { createFileRoute, Navigate } from "@tanstack/react-router";
import { usePortal } from "@/components/portal-context";
import { viewAvailable, views } from "@/components/workspace";

export const Route = createFileRoute("/p/$portalId/")({
  component: DefaultView,
});

// 默认打开第一个可用的视图。
function DefaultView() {
  const { portalId, state } = usePortal();
  const view =
    views.find((v) => viewAvailable(state, v.capability)) ??
    views.find((v) => state.capabilities.includes(v.capability)) ??
    views[0]!;
  return (
    <Navigate to={`/p/$portalId/${view.view}`} params={{ portalId }} replace />
  );
}
