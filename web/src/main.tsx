import { createRouter, RouterProvider } from "@tanstack/react-router";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { Toaster } from "@/components/ui/sonner";
import { TooltipProvider } from "@/components/ui/tooltip";
import { takeFragment } from "@/lib/portal/storage";
import { getLocale } from "@/paraglide/runtime.js";
import { routeTree } from "./routeTree.gen";
import "./index.css";

// 在路由读取地址之前取出链接 fragment 中的 portalKey（docs/architecture.md §4.1）。
const link = /^\/p\/([^/]+)/.exec(location.pathname);
if (link) takeFragment(link[1]!);

document.documentElement.lang = getLocale() === "zh" ? "zh-CN" : "en";

// 跟随系统的深色模式。
const dark = matchMedia("(prefers-color-scheme: dark)");
const applyTheme = () =>
  document.documentElement.classList.toggle("dark", dark.matches);
applyTheme();
dark.addEventListener("change", applyTheme);

const router = createRouter({ routeTree });

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router;
  }
}

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <TooltipProvider>
      <RouterProvider router={router} />
      <Toaster />
    </TooltipProvider>
  </StrictMode>,
);
