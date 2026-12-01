// Markdown 预览（按需加载）：react-markdown + remark-gfm，不渲染 HTML，排版用 Typeset。
import Markdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";

// 只显示 https 图片；相对路径的图片在 Host 上，这里显示替代文字。
// 链接只有绝对地址可以点，在新标签页打开。
const components: Components = {
  a: ({ href, children }) =>
    href && /^(https?:|mailto:)/i.test(href) ? (
      <a href={href} target="_blank" rel="noreferrer noopener">
        {children}
      </a>
    ) : (
      <span>{children}</span>
    ),
  img: ({ src, alt }) =>
    typeof src === "string" && /^https:/i.test(src) ? (
      <img src={src} alt={alt ?? ""} referrerPolicy="no-referrer" />
    ) : (
      <span className="text-muted-foreground">{alt}</span>
    ),
  table: ({ children }) => (
    <div className="typeset-scroll">
      <table>{children}</table>
    </div>
  ),
};

export default function MarkdownPreview({ text }: { text: string }) {
  return (
    <div className="typeset typeset-portal mx-auto max-w-3xl px-6 py-4">
      <Markdown remarkPlugins={[remarkGfm]} components={components}>
        {text}
      </Markdown>
    </div>
  );
}
