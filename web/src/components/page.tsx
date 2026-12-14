import type { ReactNode } from "react";
import { LanguageMenu } from "@/components/language-menu";

// 进入流程与状态页共用的居中布局；actions 放在语言菜单左边。
export function CenteredPage({
  actions,
  children,
}: {
  actions?: ReactNode;
  children: ReactNode;
}) {
  return (
    <div className="flex min-h-svh flex-col">
      <header className="flex items-center justify-end gap-1 p-3">
        {actions}
        <LanguageMenu />
      </header>
      <main className="flex flex-1 items-center justify-center p-6 pb-24">
        <div className="flex w-full max-w-sm flex-col gap-6">{children}</div>
      </main>
    </div>
  );
}
