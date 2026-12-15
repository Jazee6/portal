import { Capability } from "@portal/proto/common";
import { createFileRoute, useNavigate } from "@tanstack/react-router";
import { TriangleAlertIcon } from "lucide-react";
import { useCallback, useState } from "react";
import { FileViewer } from "@/components/file-viewer";
import { FilesView } from "@/components/files-view";
import { parentPath } from "@/lib/portal/files";
import { usePortal } from "@/components/portal-context";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { m } from "@/paraglide/messages.js";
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
  const [dirty, setDirty] = useState(false);
  const available = viewAvailable(state, Capability.FILES);
  // Access Level 降为 View 时，有未保存修改的编辑器先留着（已无法保存），让用户把内容复制走。
  if (!available && !(file && dirty)) {
    return <ViewPlaceholder capability={Capability.FILES} />;
  }
  if (file) {
    return (
      <>
        {!available && (
          <div className="p-3 pb-0">
            <Alert variant="destructive">
              <TriangleAlertIcon />
              <AlertDescription>{m.files_access_lost()}</AlertDescription>
            </Alert>
          </div>
        )}
        <FileViewer
          key={file}
          path={file}
          onClose={() => onNavigate(parentPath(file))}
          onDirtyChange={setDirty}
        />
      </>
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
