import { ChevronDownIcon, ChevronUpIcon } from "lucide-react";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useRef,
  useState,
} from "react";
import { Button } from "@/components/ui/button";
import { m } from "@/paraglide/messages.js";

// 移动超过这么多像素算拖动，不算点击。
const DRAG_THRESHOLD = 4;

// 全屏时的工具栏：平时是顶边上的小把手，点击展开，左右拖动可以让开被挡住的内容。
// 不在鼠标碰到顶边时自动滑出：那里往往是 Host 的菜单栏或窗口标题栏。
export function FullscreenToolbar({
  surface,
  children,
}: {
  // 画面所在的容器；在画面上按下时收起。
  surface: RefObject<HTMLElement | null>;
  children: ReactNode;
}) {
  const [open, setOpen] = useState(false);
  // 0 为最左，1 为最右；按自身宽度折算，展开后也不会超出屏幕。
  const [position, setPosition] = useState(0.5);
  const barRef = useRef<HTMLDivElement>(null);
  const drag = useRef<{ x: number; from: number; moved: boolean } | null>(null);

  useEffect(() => {
    if (!open) return;
    const onDown = (e: PointerEvent) => {
      const target = e.target as Node;
      // 菜单挂在 body 上，不在画面里，点菜单不会收起。
      if (
        surface.current?.contains(target) &&
        !barRef.current?.contains(target)
      )
        setOpen(false);
    };
    document.addEventListener("pointerdown", onDown, true);
    return () => document.removeEventListener("pointerdown", onDown, true);
  }, [open, surface]);

  return (
    <div
      ref={barRef}
      role="toolbar"
      aria-label={m.desktop_toolbar()}
      className="absolute top-0 z-20 flex max-w-full flex-col items-center"
      style={{
        left: `${position * 100}%`,
        transform: `translateX(${-position * 100}%)`,
      }}
    >
      {open && (
        <div className="flex max-w-full items-center gap-1 rounded-b-3xl bg-popover p-1.5 text-popover-foreground shadow-lg ring-1 ring-foreground/5 dark:ring-foreground/10">
          {children}
        </div>
      )}
      <Button
        variant="secondary"
        size="xs"
        className="w-14 touch-none rounded-t-none opacity-70 shadow-lg hover:opacity-100 focus-visible:opacity-100 pointer-coarse:h-8 pointer-coarse:w-16"
        aria-label={m.desktop_toolbar()}
        aria-expanded={open}
        onPointerDown={(e) => {
          e.currentTarget.setPointerCapture(e.pointerId);
          drag.current = { x: e.clientX, from: position, moved: false };
        }}
        onPointerMove={(e) => {
          const d = drag.current;
          const bar = barRef.current;
          if (!d || !bar || !e.currentTarget.hasPointerCapture(e.pointerId))
            return;
          const dx = e.clientX - d.x;
          if (!d.moved && Math.abs(dx) < DRAG_THRESHOLD) return;
          d.moved = true;
          const range = (bar.offsetParent?.clientWidth ?? 0) - bar.offsetWidth;
          if (range > 0)
            setPosition(Math.min(1, Math.max(0, d.from + dx / range)));
        }}
        onClick={() => {
          const moved = drag.current?.moved;
          drag.current = null;
          if (!moved) setOpen(!open);
        }}
      >
        {open ? <ChevronUpIcon /> : <ChevronDownIcon />}
      </Button>
    </div>
  );
}
