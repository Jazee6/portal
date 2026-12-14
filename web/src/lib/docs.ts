import { m } from "@/paraglide/messages.js";

// 网页上的文档页面，正文在 src/docs/<locale>/<page>.md。
export const docPages = ["usage", "self-host", "security"] as const;
export type DocPage = (typeof docPages)[number];

export function isDocPage(page: string): page is DocPage {
  return (docPages as readonly string[]).includes(page);
}

export function docTitle(page: DocPage): string {
  switch (page) {
    case "usage":
      return m.docs_usage();
    case "self-host":
      return m.docs_self_host();
    case "security":
      return m.docs_security();
  }
}
