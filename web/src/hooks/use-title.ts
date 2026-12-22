import { useEffect } from "react";
import { m } from "@/paraglide/messages.js";

// 页面标题：“Shell · Portal”。没有名字时只显示 Portal。
export function useTitle(name?: string) {
  useEffect(() => {
    document.title = name ? `${name} · ${m.app_name()}` : m.app_name();
    return () => {
      document.title = m.app_name();
    };
  }, [name]);
}
