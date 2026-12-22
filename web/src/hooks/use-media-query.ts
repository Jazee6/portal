import { useCallback, useSyncExternalStore } from "react";

export function useMediaQuery(query: string): boolean {
  const subscribe = useCallback(
    (l: () => void) => {
      const q = matchMedia(query);
      q.addEventListener("change", l);
      return () => q.removeEventListener("change", l);
    },
    [query],
  );
  return useSyncExternalStore(subscribe, () => matchMedia(query).matches);
}

// 触控设备（手机、平板）。看主要指针：带触摸屏的电脑（any-pointer 为 coarse）主要用鼠标和实体键盘。
export function useCoarsePointer(): boolean {
  return useMediaQuery("(pointer: coarse)");
}
