import { Capability } from "@portal/proto/common";
import { createFileRoute, useNavigate } from "@tanstack/react-router";
import { useCallback } from "react";
import { FilesView } from "@/components/files-view";
import { usePortal } from "@/components/portal-context";
import { ViewPlaceholder, viewAvailable } from "@/components/workspace";

// ?path=<虚拟路径> 记住当前目录，刷新后回到同一处。
export const Route = createFileRoute("/p/$portalId/files")({
  validateSearch: (search: Record<string, unknown>): { path?: string } =>
    typeof search.path === "string" && search.path.startsWith("/")
      ? { path: search.path }
      : {},
  component: FilesPage,
});

function FilesPage() {
  const { state } = usePortal();
  const { path = "/" } = Route.useSearch();
  const navigate = useNavigate({ from: Route.fullPath });
  const onNavigate = useCallback(
    (p: string) => void navigate({ search: p === "/" ? {} : { path: p } }),
    [navigate],
  );
  if (!viewAvailable(state, Capability.FILES)) {
    return <ViewPlaceholder capability={Capability.FILES} />;
  }
  return <FilesView key={path} path={path} onNavigate={onNavigate} />;
}
