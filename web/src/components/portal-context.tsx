import { createContext, useContext } from "react";
import type { PortalClient, State } from "@/lib/portal/client";

export type Admitted = Extract<State, { phase: "admitted" }>;

export const PortalContext = createContext<{
  portalId: string;
  client: PortalClient;
  state: Admitted;
} | null>(null);

// 工作区内（已接纳）使用。
export function usePortal() {
  const ctx = useContext(PortalContext);
  if (!ctx) throw new Error("usePortal outside workspace");
  return ctx;
}
