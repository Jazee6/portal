import { createContext, type ReactNode, useContext } from "react";
import { createPortal } from "react-dom";

// 工作区顶栏里留给当前视图的位置（null 表示还没挂载）。
export const ViewToolbarSlot = createContext<HTMLElement | null>(null);

// 视图把自己的工具放进工作区顶栏，整个工作区只占一行。
export function ViewToolbar({ children }: { children: ReactNode }) {
  const slot = useContext(ViewToolbarSlot);
  return slot && createPortal(children, slot);
}
