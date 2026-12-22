import { type ReactNode, useSyncExternalStore } from "react";
import { Button } from "@/components/ui/button";
import type { Mod, StickyMods } from "@/lib/portal/touch";
import { cn } from "@/lib/utils";

// 触屏上补足软键盘没有的按键（Desktop 与 Shell 共用）。按钮不获取焦点，软键盘保持原来的开合。
export function KeyBarFrame({
  className,
  ...props
}: React.ComponentProps<"div">) {
  return (
    <div
      className={cn(
        "flex flex-col gap-1 border-t bg-background p-1",
        className,
      )}
      onPointerDown={(e) => e.preventDefault()}
      onMouseDown={(e) => e.preventDefault()}
      {...props}
    />
  );
}

export function KeyRow({ children }: { children: ReactNode }) {
  return (
    <div className="flex gap-1 overflow-x-auto [scrollbar-width:none]">
      {children}
    </div>
  );
}

export function KeyButton(props: React.ComponentProps<typeof Button>) {
  return <Button variant="outline" size="sm" {...props} />;
}

const MOD_VARIANT = {
  off: "outline",
  once: "secondary",
  locked: "default",
} as const;

// 粘滞修饰键：点一下作用于下一个键，再点锁定，第三下关闭。
export function ModButton({
  mods,
  mod,
  children,
}: {
  mods: StickyMods;
  mod: Mod;
  children: ReactNode;
}) {
  const state = useSyncExternalStore(mods.subscribe, mods.getSnapshot)[mod];
  return (
    <Button
      variant={MOD_VARIANT[state]}
      size="sm"
      aria-pressed={state !== "off"}
      onClick={() => mods.tap(mod)}
    >
      {children}
    </Button>
  );
}
