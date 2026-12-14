// 文档正文：react-markdown + remark-gfm，不渲染 HTML，排版用 Typeset。
// 站内链接（以 / 开头）走路由；其他链接在新标签页打开。
import { useRouter } from "@tanstack/react-router";
import Markdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";

export function DocsMarkdown({ text }: { text: string }) {
  const router = useRouter();
  const components: Components = {
    a: ({ href, children }) =>
      href?.startsWith("/") ? (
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
      ) : (
        <a href={href} target="_blank" rel="noreferrer noopener">
          {children}
        </a>
      ),
    img: ({ src, alt }) =>
      typeof src === "string" && /^https:/i.test(src) ? (
        <img src={src} alt={alt ?? ""} referrerPolicy="no-referrer" />
      ) : null,
    table: ({ children }) => (
      <div className="typeset-scroll">
        <table>{children}</table>
      </div>
    ),
  };
  // 命令里的 {origin} 换成当前网页的源站，自部署实例显示自己的地址。
  return (
    <div className="typeset typeset-portal">
      <Markdown remarkPlugins={[remarkGfm]} components={components}>
        {text.replaceAll("{origin}", location.origin)}
      </Markdown>
    </div>
  );
}
