import { Capability } from "@portal/proto/common";
import { createFileRoute, useNavigate } from "@tanstack/react-router";
import { useCallback } from "react";
import { usePortal } from "@/components/portal-context";
import { ShellView } from "@/components/shell-view";
import { ViewPlaceholder, viewAvailable } from "@/components/workspace";

// ?session=<id> 记住选中的 Shell Session，刷新后回到同一个。
export const Route = createFileRoute("/p/$portalId/shell")({
  validateSearch: (search: Record<string, unknown>): { session?: string } =>
    typeof search.session === "string" ? { session: search.session } : {},
  component: ShellPage,
});

function ShellPage() {
  const { state } = usePortal();
  const { session } = Route.useSearch();
  const navigate = useNavigate({ from: Route.fullPath });
  const onSelect = useCallback(
    (id: string | undefined) =>
      void navigate({ search: id ? { session: id } : {}, replace: true }),
    [navigate],
  );
  if (!viewAvailable(state, Capability.SHELL)) {
    return <ViewPlaceholder capability={Capability.SHELL} />;
  }
  return <ShellView selectedId={session} onSelect={onSelect} />;
}
