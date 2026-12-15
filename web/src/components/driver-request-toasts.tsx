import { useEffect } from "react";
import { toast } from "sonner";
import { usePortal } from "@/components/portal-context";
import { desktop } from "@/lib/portal/desktop";
import { m } from "@/paraglide/messages.js";

// 作为 Driver 时，别人的申请以 Toast 提示，可以直接交出。挂在工作区上，其他视图中也能收到。
// 单独成文件：工作区引用它时不会把整个 Desktop 视图打进工作区的分包。
export function DriverRequestToasts() {
  const { client, state } = usePortal();
  const store = desktop(client);
  const you = state.driver?.you ?? false;
  useEffect(() => {
    if (!you) return;
    const shown = new Set<string>();
    const off = store.onDriverRequested((r) => {
      const id = `driver-request-${r.controllerId}`;
      shown.add(id);
      toast.info(m.desktop_driver_request({ name: r.displayName }), {
        id,
        duration: 15_000,
        action: {
          label: m.desktop_give(),
          onClick: () => {
            store
              .releaseDriver(r.controllerId)
              .catch(() => toast.error(m.desktop_request_failed()));
          },
        },
      });
    });
    // 不再是 Driver：还挂着的申请已经不能交出了，一并收起。
    return () => {
      off();
      for (const id of shown) toast.dismiss(id);
    };
  }, [store, you]);
  return null;
}
