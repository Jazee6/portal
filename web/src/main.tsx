import { StrictMode } from "react";
import { createRoot } from "react-dom/client";

// 占位入口，基础工程（路由、样式、i18n）在 M1 §5 搭建。
createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <main>Portal</main>
  </StrictMode>,
);
