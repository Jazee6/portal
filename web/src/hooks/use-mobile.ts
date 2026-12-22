import { useMediaQuery } from "@/hooks/use-media-query";

// 与 Tailwind 的 md 断点一致。第一次渲染就要取到正确的值，否则弹窗会先以 Dialog 闪一下再变成 Drawer。
export function useIsMobile() {
  return useMediaQuery("(width < 48rem)");
}
