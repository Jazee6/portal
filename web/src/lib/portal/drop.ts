// 从拖放或文件选择框得到要上传的文件（相对路径以 "/" 分隔）与其中的空目录。

export interface Picked {
  files: { file: File; rel: string }[];
  // 需要单独创建的空目录。
  dirs: string[];
}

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

export async function collect(
  entries: FileSystemEntry[] | File[],
): Promise<Picked> {
  const out: Picked = { files: [], dirs: [] };
  for (const e of entries) {
    if (e instanceof File) out.files.push({ file: e, rel: e.name });
    else await walk(e, "", out);
  }
  return out;
}

async function walk(e: FileSystemEntry, prefix: string, out: Picked) {
  const rel = prefix + e.name;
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
    for (const child of batch) await walk(child, `${rel}/`, out);
  }
  if (!any) out.dirs.push(rel);
}

// <input type="file" multiple> 或 webkitdirectory。
export function fromFileList(list: FileList): Picked {
  return {
    files: [...list].map((file) => ({
      file,
      rel: file.webkitRelativePath || file.name,
    })),
    dirs: [],
  };
}
