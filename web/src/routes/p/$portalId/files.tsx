import { Capability } from "@portal/proto/common";
import { createFileRoute, useNavigate } from "@tanstack/react-router";
import { useCallback } from "react";
import { FileViewer } from "@/components/file-viewer";
import { FilesView } from "@/components/files-view";
import { parentPath } from "@/lib/portal/files";
import { usePortal } from "@/components/portal-context";
import { ViewPlaceholder, viewAvailable } from "@/components/workspace";

// ?path=<虚拟路径> 记住当前目录，?file=<虚拟路径> 记住打开的文件，刷新后回到同一处。
export const Route = createFileRoute("/p/$portalId/files")({
  validateSearch: (
    search: Record<string, unknown>,
  ): { path?: string; file?: string } => {
    const out: { path?: string; file?: string } = {};
    for (const k of ["path", "file"] as const) {
      const v = search[k];
      if (typeof v === "string" && v.startsWith("/")) out[k] = v;
    }
    return out;
  },
  component: FilesPage,
});

function FilesPage() {
  const { state } = usePortal();
  const { path = "/", file } = Route.useSearch();
  const navigate = useNavigate({ from: Route.fullPath });
  const onNavigate = useCallback(
    (p: string) => void navigate({ search: p === "/" ? {} : { path: p } }),
    [navigate],
  );
  const onOpenFile = useCallback(
    (f: string) =>
      void navigate({
        search: { ...(path === "/" ? {} : { path }), file: f },
      }),
    [navigate, path],
  );
  if (!viewAvailable(state, Capability.FILES)) {
    return <ViewPlaceholder capability={Capability.FILES} />;
  }
  if (file) {
    return (
      <FileViewer
        key={file}
        path={file}
        onClose={() => onNavigate(parentPath(file))}
      />
    );
  }
  return (
    <FilesView
      key={path}
      path={path}
      onNavigate={onNavigate}
      onOpenFile={onOpenFile}
    />
  );
}
