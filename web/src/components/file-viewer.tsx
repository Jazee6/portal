// 文件预览与编辑：图片、音视频、PDF 用浏览器原生预览；Markdown 渲染预览并可编辑；
// 其余 5 MiB 以内的 UTF-8 文本用 CodeMirror 编辑。保存时带上打开时的版本，Host 上被改过则提示冲突。
import { ErrorCode } from "@portal/proto/common";
import { FileKind, type FileVersion } from "@portal/proto/fs";
import { useBlocker } from "@tanstack/react-router";
import {
  ArrowLeftIcon,
  DownloadIcon,
  ExternalLinkIcon,
  EyeIcon,
  FileIcon,
  PencilIcon,
  SaveIcon,
} from "lucide-react";
import {
  lazy,
  type ReactNode,
  Suspense,
  useCallback,
  useEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { toast } from "sonner";
import type { EditorHandle } from "@/components/code-editor";
import { ToolButton } from "@/components/files-view";
import { usePortal } from "@/components/portal-context";
import { TransferList } from "@/components/transfer-list";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { ButtonGroup } from "@/components/ui/button-group";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/ui/spinner";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { ViewToolbar } from "@/components/view-toolbar";
import { useIsMobile } from "@/hooks/use-mobile";
import { startDownload } from "@/lib/download";
import {
  MEDIA_MAX,
  type MediaKind,
  previewKind,
  TEXT_MAX,
} from "@/lib/file-kind";
import { formatBytes, fsErrorText } from "@/lib/files-format";
import {
  readFile,
  saveFile,
  TooLargeError,
  versionOf,
} from "@/lib/portal/content";
import { baseName, FsError, fsClient } from "@/lib/portal/files";
import { transfers } from "@/lib/portal/transfers";
import { decodeText, encodeText, type TextFile } from "@/lib/text-file";
import { m } from "@/paraglide/messages.js";

const CodeEditor = lazy(() => import("@/components/code-editor"));
const MarkdownPreview = lazy(() => import("@/components/markdown-preview"));

const REVOKE_DELAY_MS = 60_000;

type Load =
  | { status: "loading" }
  | { status: "error"; message: string }
  | { status: "tooLarge"; limit: number }
  | { status: "binary" }
  | { status: "media"; kind: MediaKind; url: string }
  | {
      status: "text";
      file: TextFile;
      version: FileVersion;
      editable: boolean;
      // 每次（重新）加载递增，用作编辑器的 key。
      generation: number;
    };

export function FileViewer({
  path,
  onClose,
  onDirtyChange,
}: {
  path: string;
  onClose: () => void;
  // 有没有未保存的修改（Access Level 降为 View 时，页面据此决定是否留着编辑器）。
  onDirtyChange?: (dirty: boolean) => void;
}) {
  const { client } = usePortal();
  const fs = fsClient(client);
  const queue = transfers(client);
  const usable = useSyncExternalStore(
    useCallback((l: () => void) => fs.onUsable(l), [fs]),
    () => fs.isUsable(),
  );
  const name = baseName(path);
  const kind = previewKind(name);

  const [load, setLoad] = useState<Load>({ status: "loading" });
  const [reload, setReload] = useState(0);
  // 已加载成功：断线续连后不重新读取，编辑内容不丢。
  const loaded = useRef(false);
  const generation = useRef(0);

  useEffect(() => {
    if (!usable || loaded.current) return;
    const ac = new AbortController();
    setLoad({ status: "loading" });
    const pk = previewKind(baseName(path));
    void (async () => {
      const entry = await fs.stat(path);
      if (entry.kind === FileKind.DIRECTORY)
        throw new FsError(ErrorCode.IS_A_DIRECTORY);
      const media = pk.kind !== "markdown" && pk.kind !== "text";
      const { bytes, version } = await readFile(
        fs,
        path,
        media ? MEDIA_MAX : TEXT_MAX,
        ac.signal,
      );
      if (ac.signal.aborted) return;
      loaded.current = true;
      if (media) {
        const blob = new Blob([bytes as Uint8Array<ArrayBuffer>], {
          type: pk.mime,
        });
        // SVG 用 data: URL：同源 blob: 在新标签页里打开会作为 SVG 文档执行脚本，
        // data: 是不透明源，浏览器也不允许页面把它当顶层文档打开。
        const url =
          pk.mime === SVG_MIME
            ? await dataUrl(blob)
            : URL.createObjectURL(blob);
        if (ac.signal.aborted) return;
        setLoad({ status: "media", kind: pk.kind, url });
        return;
      }
      const text = decodeText(bytes);
      if (!text) return setLoad({ status: "binary" });
      setLoad({
        status: "text",
        file: text,
        version,
        // 符号链接保存时会被替换成普通文件，只能查看。
        editable: entry.kind === FileKind.FILE,
        generation: ++generation.current,
      });
    })().catch((e: unknown) => {
      if (ac.signal.aborted) return;
      if (e instanceof TooLargeError) {
        loaded.current = true;
        const limit = pk.kind === "markdown" || pk.kind === "text";
        setLoad({ status: "tooLarge", limit: limit ? TEXT_MAX : MEDIA_MAX });
      } else {
        setLoad({ status: "error", message: fsErrorText(e) });
      }
    });
    return () => ac.abort();
    // reload 只用来触发重新读取。
    // oxlint-disable-next-line react/exhaustive-deps, react/exhaustive-effect-dependencies
  }, [fs, path, usable, reload]);

  // blob URL 跟着 load 走：断线续连不会重新读取，不能在加载 effect 的 cleanup 里回收。
  const mediaUrl = load.status === "media" ? load.url : "";
  // 晚一分钟回收：刚在新标签页打开的 PDF 等还要用它加载。
  useEffect(
    () => () => {
      if (mediaUrl.startsWith("blob:"))
        setTimeout(() => URL.revokeObjectURL(mediaUrl), REVOKE_DELAY_MS);
    },
    [mediaUrl],
  );

  const retry = () => {
    loaded.current = false;
    setReload((n) => n + 1);
  };

  const download = () => startDownload(queue, [{ path, name, dir: false }]);

  let body: ReactNode;
  let tools: ReactNode = null;
  let editor: ReactNode = null;
  switch (load.status) {
    case "loading":
      body = (
        <div className="flex flex-1 flex-col gap-2 p-4">
          <Skeleton className="h-4 w-2/3" />
          <Skeleton className="h-4 w-1/2" />
          <Skeleton className="flex-1" />
        </div>
      );
      break;
    case "error":
      body = (
        <Problem
          title={m.files_preview_failed()}
          description={load.message}
          action={
            <Button variant="outline" onClick={retry} disabled={!usable}>
              {m.retry()}
            </Button>
          }
        />
      );
      break;
    case "tooLarge":
      body = (
        <Problem
          title={m.files_too_large()}
          description={m.files_too_large_description({
            limit: formatBytes(load.limit),
          })}
          action={<DownloadButton onClick={download} disabled={!usable} />}
        />
      );
      break;
    case "binary":
      body = (
        <Problem
          title={m.files_unsupported()}
          description={m.files_unsupported_description()}
          action={<DownloadButton onClick={download} disabled={!usable} />}
        />
      );
      break;
    case "media":
      body = (
        <MediaPreview
          kind={load.kind}
          url={load.url}
          name={name}
          fallback={
            <Problem
              title={m.files_media_failed()}
              description={m.files_media_failed_description()}
              action={<DownloadButton onClick={download} disabled={!usable} />}
            />
          }
        />
      );
      if (load.kind === "pdf") {
        tools = (
          <ToolButton
            label={m.files_open_new_tab()}
            onClick={() => window.open(load.url, "_blank", "noopener")}
          >
            <ExternalLinkIcon />
          </ToolButton>
        );
      }
      break;
    case "text":
      editor = (
        <TextEditor
          key={load.generation}
          path={path}
          name={name}
          markdown={kind.kind === "markdown"}
          load={load}
          usable={usable}
          onReload={retry}
          onClose={onClose}
          download={download}
          onDirtyChange={onDirtyChange}
        />
      );
      break;
  }

  if (editor) return editor;
  return (
    <Frame
      name={name}
      onClose={onClose}
      tools={
        <>
          {tools}
          <ToolButton
            label={m.files_download()}
            onClick={download}
            disabled={!usable}
          >
            <DownloadIcon />
          </ToolButton>
        </>
      }
    >
      {body}
    </Frame>
  );
}

function Frame({
  name,
  badge,
  tabs,
  onClose,
  tools,
  children,
}: {
  name: string;
  badge?: ReactNode;
  tabs?: ReactNode;
  onClose: () => void;
  tools: ReactNode;
  children: ReactNode;
}) {
  const { client } = usePortal();
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <ViewToolbar>
        <ToolButton label={m.files_back()} onClick={onClose}>
          <ArrowLeftIcon />
        </ToolButton>
        <span className="min-w-0 truncate text-sm font-medium" title={name}>
          {name}
        </span>
        {badge}
        <div className="flex-1" />
        {tabs}
        <ButtonGroup>{tools}</ButtonGroup>
      </ViewToolbar>
      <div className="relative flex min-h-0 flex-1 flex-col overflow-auto">
        {children}
      </div>
      <TransferList store={transfers(client)} />
    </div>
  );
}

function DownloadButton({
  onClick,
  disabled,
}: {
  onClick: () => void;
  disabled: boolean;
}) {
  return (
    <Button variant="outline" onClick={onClick} disabled={disabled}>
      <DownloadIcon />
      {m.files_download()}
    </Button>
  );
}

function Problem({
  title,
  description,
  action,
}: {
  title: string;
  description: string;
  action: ReactNode;
}) {
  return (
    <Empty>
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <FileIcon />
        </EmptyMedia>
        <EmptyTitle>{title}</EmptyTitle>
        <EmptyDescription>{description}</EmptyDescription>
      </EmptyHeader>
      <EmptyContent>{action}</EmptyContent>
    </Empty>
  );
}

function MediaPreview({
  kind,
  url,
  name,
  fallback,
}: {
  kind: MediaKind;
  url: string;
  name: string;
  fallback: ReactNode;
}) {
  const [failed, setFailed] = useState(false);
  if (failed) return fallback;
  const fail = () => setFailed(true);
  switch (kind) {
    case "image":
      return (
        <div className="flex flex-1 items-center justify-center p-4">
          <img
            src={url}
            alt={name}
            onError={fail}
            className="max-h-full max-w-full object-contain"
          />
        </div>
      );
    case "video":
      return (
        <div className="flex flex-1 items-center justify-center bg-black">
          {/* oxlint-disable-next-line jsx-a11y/media-has-caption -- Host 上的任意视频没有字幕轨 */}
          <video
            src={url}
            controls
            onError={fail}
            className="max-h-full max-w-full"
          />
        </div>
      );
    case "audio":
      return (
        <div className="flex flex-1 items-center justify-center p-4">
          {/* oxlint-disable-next-line jsx-a11y/media-has-caption -- 同上 */}
          <audio
            src={url}
            controls
            onError={fail}
            className="w-full max-w-md"
          />
        </div>
      );
    case "pdf":
      // sandbox 会让 Chrome 拒绝显示内置的 PDF 阅读器；blob 的类型来自白名单，只可能是 application/pdf。
      // oxlint-disable-next-line react/iframe-missing-sandbox
      return <iframe src={url} title={name} className="size-full flex-1" />;
  }
}

function TextEditor({
  path,
  name,
  markdown,
  load,
  usable,
  onReload,
  onClose,
  download,
  onDirtyChange,
}: {
  path: string;
  name: string;
  markdown: boolean;
  load: Extract<Load, { status: "text" }>;
  usable: boolean;
  onReload: () => void;
  onClose: () => void;
  download: () => void;
  onDirtyChange?: (dirty: boolean) => void;
}) {
  const { client } = usePortal();
  const fs = fsClient(client);
  const editor = useRef<EditorHandle>(null);
  const version = useRef<FileVersion | null>(load.version);
  const [dirty, setDirty] = useState(false);
  const [saving, setSaving] = useState(false);
  const [conflict, setConflict] = useState(false);
  const [mode, setMode] = useState<"preview" | "edit">(
    markdown ? "preview" : "edit",
  );
  const [previewText, setPreviewText] = useState(load.file.text);
  const editable = load.editable;
  const mobile = useIsMobile();

  useEffect(() => {
    onDirtyChange?.(dirty);
  }, [dirty, onDirtyChange]);
  useEffect(() => () => onDirtyChange?.(false), [onDirtyChange]);

  const blocker = useBlocker({
    shouldBlockFn: () => dirty,
    enableBeforeUnload: () => dirty,
    withResolver: true,
  });

  const save = async (force = false) => {
    // Mod-s 在没有修改时不保存，免得白白刷新修改时间。
    if (!editable || saving || !usable || (!force && !dirty)) return;
    const text = editor.current?.getText() ?? load.file.text;
    setSaving(true);
    try {
      // 覆盖时以 Host 上的当前版本为准：仍走版本检查，权限位得以保留；文件已被删除时直接创建。
      // 用局部变量：保存失败时 version.current 仍是打开时的版本，下次普通保存还会检查冲突。
      const expected = force ? await currentVersion(fs, path) : version.current;
      const entry = await saveFile(
        fs,
        path,
        encodeText(text, load.file),
        expected ?? undefined,
      );
      version.current = versionOf(entry);
      // 保存期间又有输入时仍算未保存。
      if (editor.current?.getText() === text) setDirty(false);
      setConflict(false);
      toast.success(m.files_saved());
    } catch (e) {
      if (e instanceof FsError && e.code === ErrorCode.FILE_CHANGED) {
        setConflict(true);
      } else {
        toast.error(fsErrorText(e));
      }
    } finally {
      setSaving(false);
    }
  };
  const saveRef = useRef(save);
  useEffect(() => {
    saveRef.current = save;
  });
  const onSave = useCallback(() => void saveRef.current(), []);
  const onDirty = useCallback(() => setDirty(true), []);

  const switchMode = (v: "preview" | "edit") => {
    if (v === "preview")
      setPreviewText(editor.current?.getText() ?? load.file.text);
    setMode(v);
    if (v === "edit") requestAnimationFrame(() => editor.current?.focus());
  };

  return (
    <Frame
      name={name}
      onClose={onClose}
      badge={
        !editable ? (
          <Badge variant="secondary">{m.files_read_only()}</Badge>
        ) : dirty ? (
          <Badge variant="outline">{m.files_unsaved()}</Badge>
        ) : null
      }
      tabs={
        markdown &&
        !mobile && (
          <Tabs
            value={mode}
            onValueChange={(v) => switchMode(v as "preview" | "edit")}
          >
            <TabsList>
              <TabsTrigger value="preview">{m.files_preview()}</TabsTrigger>
              <TabsTrigger value="edit">{m.files_edit()}</TabsTrigger>
            </TabsList>
          </Tabs>
        )
      }
      tools={
        <>
          {/* 手机上放不下标签，换成一个来回切换的按钮。 */}
          {markdown && mobile && (
            <ToolButton
              label={mode === "preview" ? m.files_edit() : m.files_preview()}
              onClick={() =>
                switchMode(mode === "preview" ? "edit" : "preview")
              }
            >
              {mode === "preview" ? <PencilIcon /> : <EyeIcon />}
            </ToolButton>
          )}
          {editable && (
            <ToolButton
              label={m.files_save()}
              onClick={onSave}
              disabled={!dirty || saving || !usable}
            >
              {saving ? <Spinner /> : <SaveIcon />}
            </ToolButton>
          )}
          <ToolButton
            label={m.files_download()}
            onClick={download}
            disabled={!usable}
          >
            <DownloadIcon />
          </ToolButton>
        </>
      }
    >
      <Suspense
        fallback={
          <div className="flex flex-1 flex-col gap-2 p-4">
            <Skeleton className="h-4 w-2/3" />
            <Skeleton className="flex-1" />
          </div>
        }
      >
        {mode === "preview" && <MarkdownPreview text={previewText} />}
        {/* 预览时编辑器保持挂载（隐藏），撤销记录不丢。 */}
        <div className={mode === "edit" ? "min-h-0 flex-1" : "hidden"}>
          <CodeEditor
            handle={editor}
            initial={load.file.text}
            filename={name}
            readOnly={!editable}
            onDirty={onDirty}
            onSave={onSave}
          />
        </div>
      </Suspense>

      <AlertDialog open={conflict} onOpenChange={setConflict}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{m.files_conflict_title()}</AlertDialogTitle>
            <AlertDialogDescription>
              {m.files_conflict_description()}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{m.cancel()}</AlertDialogCancel>
            <Button
              variant="outline"
              onClick={() => {
                setConflict(false);
                setDirty(false);
                onReload();
              }}
            >
              {m.files_reload()}
            </Button>
            <AlertDialogAction
              variant="destructive"
              onClick={() => void save(true)}
              disabled={saving}
            >
              {saving && <Spinner />}
              {m.files_overwrite()}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog
        open={blocker.status === "blocked"}
        onOpenChange={(o) => !o && blocker.reset?.()}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{m.files_leave_title()}</AlertDialogTitle>
            <AlertDialogDescription>
              {m.files_leave_description()}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{m.cancel()}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              onClick={() => blocker.proceed?.()}
            >
              {m.files_discard()}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </Frame>
  );
}

// currentVersion 返回文件在 Host 上的当前版本；不存在时为 null。
async function currentVersion(
  fs: ReturnType<typeof fsClient>,
  path: string,
): Promise<FileVersion | null> {
  let entry;
  try {
    entry = await fs.stat(path);
  } catch (e) {
    if (e instanceof FsError && e.code === ErrorCode.NOT_FOUND) return null;
    throw e;
  }
  // 换成了目录或符号链接：Host 每次都会回 FILE_CHANGED，覆盖会无限弹回冲突。
  if (entry.kind !== FileKind.FILE)
    throw new FsError(
      entry.kind === FileKind.DIRECTORY
        ? ErrorCode.IS_A_DIRECTORY
        : ErrorCode.ALREADY_EXISTS,
    );
  return versionOf(entry);
}

const SVG_MIME = "image/svg+xml";

function dataUrl(blob: Blob): Promise<string> {
  return new Promise((resolve, reject) => {
    const r = new FileReader();
    r.addEventListener("load", () => resolve(r.result as string));
    r.addEventListener("error", () => reject(r.error));
    r.readAsDataURL(blob);
  });
}
