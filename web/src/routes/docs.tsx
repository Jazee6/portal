import {
  createFileRoute,
  Link,
  Outlet,
  useParams,
} from "@tanstack/react-router";
import { LanguageMenu } from "@/components/language-menu";
import { Button } from "@/components/ui/button";
import { docPages, docTitle } from "@/lib/docs";
import { m } from "@/paraglide/messages.js";

export const Route = createFileRoute("/docs")({ component: DocsLayout });

// 文档页的布局：顶部是首页链接、各页导航和语言菜单。
function DocsLayout() {
  const { page } = useParams({ strict: false });
  return (
    <div className="flex min-h-svh flex-col">
      <header className="mx-auto flex w-full max-w-3xl items-center gap-1 px-3 py-3">
        <Button
          variant="ghost"
          size="sm"
          nativeButton={false}
          render={<Link to="/" />}
        >
          {m.app_name()}
        </Button>
        <nav className="flex flex-1 items-center gap-1 overflow-x-auto">
          {docPages.map((p) => (
            <Button
              key={p}
              variant={p === page ? "secondary" : "ghost"}
              size="sm"
              nativeButton={false}
              render={<Link to="/docs/$page" params={{ page: p }} />}
            >
              {docTitle(p)}
            </Button>
          ))}
        </nav>
        <LanguageMenu />
      </header>
      <main className="mx-auto w-full max-w-3xl px-6 pt-2 pb-24">
        <Outlet />
      </main>
    </div>
  );
}
