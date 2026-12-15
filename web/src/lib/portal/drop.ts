// 从拖放或文件选择框得到要上传的文件（相对路径以 "/" 分隔）与其中的空目录。

export interface Picked {
  files: { file: File; rel: string }[];
  // 需要单独创建的空目录。
  dirs: string[];
  // 读不出来或名字不合法而跳过的条目数。
  skipped: number;
}

// 目录嵌套上限：符号链接成环时 readEntries 会无限往下走。
const MAX_DEPTH = 64;

// 必须在 drop 事件里同步调用：第一个 await 之后 DataTransfer 就失效了。
export function dropEntries(dt: DataTransfer): FileSystemEntry[] | File[] {
  const items = [...dt.items].filter((i) => i.kind === "file");
  if (items.length && typeof items[0].webkitGetAsEntry === "function") {
    const entries = items
      .map((i) => i.webkitGetAsEntry())
      .filter((e) => e !== null);
    if (entries.length) return entries;
  }
  return [...dt.files];
}

// safeRel 判断相对路径能否拼到上传目录下：每段非空，不是 "." / ".."，不含反斜杠与 NUL。
export function safeRel(rel: string): boolean {
  return rel
    .split("/")
    .every((s) => s !== "" && s !== "." && s !== ".." && !/[\\\0]/.test(s));
}

export async function collect(
  entries: FileSystemEntry[] | File[],
): Promise<Picked> {
  const out: Picked = { files: [], dirs: [], skipped: 0 };
  for (const e of entries) {
    if (e instanceof File) add(out, e, e.name);
    else await walk(e, "", out, 0);
  }
  return out;
}

function add(out: Picked, file: File, rel: string) {
  if (safeRel(rel)) out.files.push({ file, rel });
  else out.skipped++;
}

async function walk(
  e: FileSystemEntry,
  prefix: string,
  out: Picked,
  depth: number,
) {
  const rel = prefix + e.name;
  if (!safeRel(rel) || depth > MAX_DEPTH) {
    out.skipped++;
    return;
  }
  // 单个读不出来的文件（权限、坏掉的符号链接）只跳过它，不让整批失败。
  try {
    if (e.isFile) {
      const file = await new Promise<File>((resolve, reject) =>
        (e as FileSystemFileEntry).file(resolve, reject),
      );
      out.files.push({ file, rel });
      return;
    }
    if (!e.isDirectory) return;
    const reader = (e as FileSystemDirectoryEntry).createReader();
    let any = false;
    // readEntries 每次只返回一批（Chromium 为 100 个），读到空为止。
    for (;;) {
      const batch = await new Promise<FileSystemEntry[]>((resolve, reject) =>
        reader.readEntries(resolve, reject),
      );
      if (!batch.length) break;
      any = true;
      for (const child of batch) await walk(child, `${rel}/`, out, depth + 1);
    }
    if (!any) out.dirs.push(rel);
  } catch {
    out.skipped++;
  }
}

// <input type="file" multiple> 或 webkitdirectory。
export function fromFileList(list: FileList): Picked {
  const out: Picked = { files: [], dirs: [], skipped: 0 };
  for (const file of list) add(out, file, file.webkitRelativePath || file.name);
  return out;
}
