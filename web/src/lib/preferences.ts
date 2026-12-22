// 这个浏览器里的界面偏好，存于 localStorage；其他标签页改了也跟着更新。
import { useSyncExternalStore } from "react";
import type { TouchMode } from "@/lib/portal/touch";

export interface Preference<T> {
  get: () => T;
  set: (value: T) => void;
  subscribe: (l: () => void) => () => void;
}

function preference<T extends string | number>(
  key: string,
  parse: (raw: string | null) => T,
): Preference<T> {
  const read = () => {
    try {
      return parse(localStorage.getItem(key));
    } catch {
      return parse(null);
    }
  };
  let value = read();
  const listeners = new Set<() => void>();
  const update = (next: T) => {
    if (next === value) return;
    value = next;
    for (const l of listeners) l();
  };
  globalThis.addEventListener?.("storage", (e) => {
    if (e.key === key || e.key === null) update(read());
  });
  return {
    get: () => value,
    set: (next) => {
      try {
        localStorage.setItem(key, String(next));
      } catch {
        // 隐私模式等情况下不可用：只在这个标签页里生效。
      }
      update(next);
    },
    subscribe: (l) => {
      listeners.add(l);
      return () => listeners.delete(l);
    },
  };
}

function oneOf<T extends string>(first: T, ...rest: T[]) {
  return (raw: string | null): T => rest.find((v) => v === raw) ?? first;
}

export type Theme = "system" | "light" | "dark";
export const themePreference = preference<Theme>(
  "portal.theme",
  oneOf<Theme>("system", "light", "dark"),
);

// 物理键盘的输入法：host 时按键原样转发，由 Host 的输入法组合；local 时由本机输入法组合，结果作为文字发送。
// 触屏总是用本机的（只读会收起软键盘）。
export type ImeMode = "host" | "local";
export const imePreference = preference<ImeMode>(
  "portal.ime",
  oneOf<ImeMode>("host", "local"),
);

export const touchModePreference = preference<TouchMode>(
  "portal.touchMode",
  oneOf<TouchMode>("trackpad", "direct"),
);

export const TERMINAL_FONT_SIZES = [11, 12, 13, 14, 15, 16, 18, 20];
export const terminalFontSizePreference = preference<number>(
  "portal.terminalFontSize",
  (raw) => TERMINAL_FONT_SIZES.find((n) => String(n) === raw) ?? 13,
);

export function usePreference<T>(p: Preference<T>): T {
  return useSyncExternalStore(p.subscribe, p.get);
}
