import { createFileRoute, redirect } from "@tanstack/react-router";
import { useEffect } from "react";
import { DocsMarkdown } from "@/components/docs-markdown";
import { Skeleton } from "@/components/ui/skeleton";
import { docTitle, isDocPage } from "@/lib/docs";
import { m } from "@/paraglide/messages.js";
import { baseLocale, getLocale } from "@/paraglide/runtime.js";

// 每页每种语言一个 Markdown 文件，按需加载。
const sources = import.meta.glob<string>("../../docs/*/*.md", {
  query: "?raw",
  import: "default",
});

export const Route = createFileRoute("/docs/$page")({
  beforeLoad: ({ params }) => {
    if (!isDocPage(params.page)) {
      throw redirect({ to: "/docs/$page", params: { page: "usage" } });
    }
  },
  // 当前语言缺这一页时退回 baseLocale。
  loader: ({ params }) =>
    (
      sources[`../../docs/${getLocale()}/${params.page}.md`] ??
      sources[`../../docs/${baseLocale}/${params.page}.md`]!
    )(),
  pendingComponent: DocsPending,
  component: DocsPage,
});

function DocsPage() {
  const { page } = Route.useParams();
  const text = Route.useLoaderData();
  useEffect(() => {
    if (!isDocPage(page)) return;
    document.title = `${docTitle(page)} · ${m.app_name()}`;
    return () => {
      document.title = m.app_name();
    };
  }, [page]);
  return <DocsMarkdown text={text} />;
}

function DocsPending() {
  return (
    <div className="flex flex-col gap-4 pt-6">
      <Skeleton className="h-9 w-40" />
      <Skeleton className="h-4 w-full" />
      <Skeleton className="h-4 w-2/3" />
    </div>
  );
}
