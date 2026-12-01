import { toast } from "sonner";
import {
  isAbort,
  pickTargets,
  type SaveTarget,
  streamTarget,
  supportsFsa,
} from "@/lib/portal/save";
import type { Transfers } from "@/lib/portal/transfers";
import { m } from "@/paraglide/messages.js";

// startDownload 把文件或目录（打包为 zip）加入下载队列。保存对话框必须在点击的同一个任务里打开。
export function startDownload(
  queue: Transfers,
  items: { path: string; name: string; dir: boolean }[],
): void {
  const names = items.map((r) => (r.dir ? `${r.name}.zip` : r.name));
  const enqueue = (targets: SaveTarget[]) =>
    queue.download(
      items.map((r, i) => ({
        path: r.path,
        name: names[i],
        archive: r.dir,
        target: targets[i],
      })),
    );
  if (!supportsFsa()) return enqueue(names.map((n) => streamTarget(n)));
  pickTargets(names).then(enqueue, (e) => {
    if (!isAbort(e)) toast.error(m.files_error_failed());
  });
}
