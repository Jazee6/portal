// 每个标签页每个 Portal 一个 PortalClient，首页的 Join Code 流程与 /p/$portalId 共用同一个实例。
import { PortalClient } from "./client";
import * as storage from "./storage";

const clients = new Map<string, PortalClient>();
// 正在使用某个实例的页面数；降到 0 时释放（凭据留在 sessionStorage，回到这个页面时续连）。
const users = new Map<string, number>();

export function getClient(portalId: string): PortalClient {
  let c = clients.get(portalId);
  if (!c) {
    c = new PortalClient(portalId);
    clients.set(portalId, c);
  }
  return c;
}

// /p/$portalId 挂载期间占用实例，返回的函数在卸载时调用。释放推迟到下一个任务：
// StrictMode 会立即卸载再挂载一次，后退再前进也可能只是换一次页面组件。
export function retain(portalId: string): () => void {
  users.set(portalId, (users.get(portalId) ?? 0) + 1);
  return () => {
    users.set(portalId, (users.get(portalId) ?? 1) - 1);
    setTimeout(() => {
      if ((users.get(portalId) ?? 0) > 0) return;
      users.delete(portalId);
      clients.get(portalId)?.dispose();
      clients.delete(portalId);
    }, 0);
  };
}

// 离开 Portal：断开连接并清除本标签页的凭据。
export function leave(portalId: string): void {
  clients.get(portalId)?.dispose();
  clients.delete(portalId);
  storage.forget(portalId);
}
