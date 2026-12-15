// 文档正文：react-markdown + remark-gfm，不渲染 HTML，排版用 Typeset。
// 站内链接（以 / 开头）走路由，页内锚点原地跳转，http(s) / mailto 链接在新标签页打开，其他链接只显示文字。
import { useRouter } from "@tanstack/react-router";
import type { ComponentProps } from "react";
import Markdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";

function DocLink({ href, children }: ComponentProps<"a">) {
  const router = useRouter();
  // "//host/path" 是协议相对的外链，不能当站内路由。
  if (href?.startsWith("/") && !href.startsWith("//")) {
    return (
      <a
        href={href}
        onClick={(e) => {
          if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
          e.preventDefault();
          void router.navigate({ href });
        }}
      >
        {children}
      </a>
    );
  }
  if (href?.startsWith("#")) return <a href={href}>{children}</a>;
  if (href && /^(https?:|mailto:)/i.test(href)) {
    return (
      <a href={href} target="_blank" rel="noreferrer noopener">
        {children}
      </a>
    );
  }
  // 被 react-markdown 净化掉（空串）或不认识的协议。
  return <span>{children}</span>;
}

function DocImage({ src, alt }: ComponentProps<"img">) {
  return typeof src === "string" && /^https:/i.test(src) ? (
    <img src={src} alt={alt ?? ""} referrerPolicy="no-referrer" />
  ) : null;
}

function DocTable({ children }: ComponentProps<"table">) {
  return (
    <div className="typeset-scroll">
      <table>{children}</table>
    </div>
  );
}

const components: Components = { a: DocLink, img: DocImage, table: DocTable };

export function DocsMarkdown({ text }: { text: string }) {
  // 命令里的 {origin} 换成当前网页的源站，自部署实例显示自己的地址。
  return (
    <div className="typeset typeset-portal">
      <Markdown remarkPlugins={[remarkGfm]} components={components}>
        {text.replaceAll("{origin}", location.origin)}
      </Markdown>
    </div>
  );
}
