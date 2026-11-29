// 每个标签页每个 Portal 一个 PortalClient，首页的 Join Code 流程与 /p/$portalId 共用同一个实例。
import { PortalClient } from "./client";
import * as storage from "./storage";

const clients = new Map<string, PortalClient>();

export function getClient(portalId: string): PortalClient {
  let c = clients.get(portalId);
  if (!c) {
    c = new PortalClient(portalId);
    clients.set(portalId, c);
  }
  return c;
}

// 离开 Portal：断开连接并清除本标签页的凭据。
export function leave(portalId: string): void {
  clients.get(portalId)?.dispose();
  clients.delete(portalId);
  storage.forget(portalId);
}
