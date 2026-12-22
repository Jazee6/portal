// 每个标签页的 Portal 凭据，存于 sessionStorage（docs/architecture.md §4.1、§4.4）。
import { type Bytes, equal, fromBase64Url, toBase64Url } from "./bytes";

export interface Stored {
  portalKey: Bytes;
  displayName?: string;
  resumeToken?: Bytes;
}

interface Raw {
  key: string;
  name?: string;
  resume?: string;
}

const prefix = "portal:";
const NAME_KEY = "portal:displayName";

// sessionStorage 被禁用或写满时退回标签页内存：这个标签页照常能连，只是刷新后要重新进入。
const memory = new Map<string, string>();

function getItem(k: string): string | null {
  if (memory.has(k)) return memory.get(k)!;
  try {
    return sessionStorage.getItem(k);
  } catch {
    return null;
  }
}

function setItem(k: string, v: string) {
  try {
    sessionStorage.setItem(k, v);
    memory.delete(k);
  } catch {
    memory.set(k, v);
  }
}

function removeItem(k: string) {
  memory.delete(k);
  try {
    sessionStorage.removeItem(k);
  } catch {
    // 不可用。
  }
}

export function load(portalId: string): Stored | null {
  try {
    const raw = JSON.parse(getItem(prefix + portalId) ?? "null") as Raw | null;
    const portalKey = raw && fromBase64Url(raw.key);
    if (!raw || portalKey?.length !== 32) return null;
    const resumeToken = raw.resume ? fromBase64Url(raw.resume) : null;
    return {
      portalKey,
      displayName: raw.name,
      resumeToken: resumeToken ?? undefined,
    };
  } catch {
    return null;
  }
}

export function save(portalId: string, s: Stored): void {
  const raw: Raw = {
    key: toBase64Url(s.portalKey),
    name: s.displayName,
    resume: s.resumeToken && toBase64Url(s.resumeToken),
  };
  setItem(prefix + portalId, JSON.stringify(raw));
}

export function update(portalId: string, patch: Partial<Stored>): void {
  const s = load(portalId);
  if (s) save(portalId, { ...s, ...patch });
}

// 链接 fragment 中的 portalKey：存入 sessionStorage 后从地址栏清除。返回是否取到了有效的 portalKey。
export function takeFragment(portalId: string): boolean {
  let hash = location.hash.slice(1);
  if (!hash) return false;
  try {
    hash = decodeURIComponent(hash);
  } catch {
    // 不是合法的百分号编码：按原样解析。
  }
  const key = fromBase64Url(hash);
  try {
    history.replaceState(
      history.state,
      "",
      location.pathname + location.search,
    );
  } catch {
    // 某些嵌入环境不允许改地址：至少不能挡住页面加载。
  }
  if (key?.length !== 32) return false;
  const old = load(portalId);
  // 新链接（如 Rotation 后）作废本标签页旧的续连凭据。
  const same = old && equal(old.portalKey, key);
  save(
    portalId,
    same ? old : { portalKey: key, displayName: old?.displayName },
  );
  return true;
}

export function forget(portalId: string): void {
  removeItem(prefix + portalId);
}

// 上次使用的显示名，用于预填表单。
export function lastDisplayName(): string {
  try {
    return localStorage.getItem(NAME_KEY) ?? "";
  } catch {
    return "";
  }
}

export function rememberDisplayName(name: string): void {
  try {
    localStorage.setItem(NAME_KEY, name);
  } catch {
    // 隐私模式等情况下不可用。
  }
}
