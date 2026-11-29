import { useSyncExternalStore } from "react";
import type { PortalClient, State } from "@/lib/portal/client";

export function usePortalState(client: PortalClient): State {
  return useSyncExternalStore(client.subscribe, client.getState);
}
