import { FileKind, type FileEntry } from "@portal/proto/fs";
import {
  createColumnHelper,
  rowSelectionFeature,
  rowSortingFeature,
  type RowSelectionState,
  type SortingState,
  tableFeatures,
  useTable,
} from "@tanstack/react-table";
import {
  ArrowDownIcon,
  ArrowUpIcon,
  DownloadIcon,
  FileIcon,
  FileSymlinkIcon,
  FolderIcon,
  FolderPlusIcon,
  FolderSymlinkIcon,
  FolderUpIcon,
  MoreHorizontalIcon,
  PencilIcon,
  PlusIcon,
  RefreshCwIcon,
  SearchIcon,
  Trash2Icon,
  UploadIcon,
  XIcon,
} from "lucide-react";
import {
  createContext,
  type DragEvent,
  type MouseEvent,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { toast } from "sonner";
import { NameDialog } from "@/components/name-dialog";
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
import {
  Breadcrumb,
  BreadcrumbEllipsis,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb";
import { Button } from "@/components/ui/button";
import { ButtonGroup } from "@/components/ui/button-group";
import { Checkbox } from "@/components/ui/checkbox";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/ui/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import { ViewToolbar } from "@/components/view-toolbar";
import { useIsMobile } from "@/hooks/use-mobile";
import { startDownload } from "@/lib/download";
import { formatBytes, formatTime, fsErrorText } from "@/lib/files-format";
import {
  collect,
  dropEntries,
  fromFileList,
  type Picked,
} from "@/lib/portal/drop";
import { fsClient, joinPath, pathSegments } from "@/lib/portal/files";
import { transfers } from "@/lib/portal/transfers";
import { m } from "@/paraglide/messages.js";
import { getLocale } from "@/paraglide/runtime.js";

interface Row extends FileEntry {
  path: string;
  // 目录或指向目录的符号链接。
  dir: boolean;
}

type Listing =
  | { status: "loading" }
  | { status: "ready"; rows: Row[] }
  | { status: "error"; message: string };

const features = tableFeatures({ rowSortingFeature, rowSelectionFeature });
const helper = createColumnHelper<typeof features, Row>();

// 单元格经 context 取得操作，columns 本身保持稳定（模块级常量）。
interface Actions {
  open(row: Row): void;
  download(rows: Row[]): void;
  rename(row: Row): void;
  remove(rows: Row[]): void;
}

const ActionsContext = createContext<Actions | null>(null);

function useActions(): Actions {
  return useContext(ActionsContext)!;
}

function SortHeader({
  label,
  sorted,
  onClick,
}: {
  label: string;
  sorted: false | "asc" | "desc";
  onClick?: (e: unknown) => void;
}) {
  return (
    // 抵消按钮的内边距，文字与下面的单元格对齐。
    <Button variant="ghost" size="sm" className="-ml-3" onClick={onClick}>
      {label}
      {sorted === "asc" && <ArrowUpIcon />}
      {sorted === "desc" && <ArrowDownIcon />}
    </Button>
  );
}

function EntryIcon({ r }: { r: Row }) {
  const className = "text-muted-foreground";
  if (r.kind === FileKind.SYMLINK) {
    return r.dir ? (
      <FolderSymlinkIcon className={className} />
    ) : (
      <FileSymlinkIcon className={className} />
    );
  }
  return r.dir ? (
    <FolderIcon className={className} />
  ) : (
    <FileIcon className={className} />
  );
}

function NameCell({ r }: { r: Row }) {
  const actions = useActions();
  const label = (
    <>
      <EntryIcon r={r} />
      <span className="truncate">{r.name}</span>
    </>
  );
  // 名字不是 UTF-8，Host 找不回这一项：只显示。
  if (r.invalidName)
    return (
      <Tooltip>
        <TooltipTrigger
          render={
            <span className="inline-flex max-w-full items-center gap-1.5 text-muted-foreground" />
          }
        >
          {label}
        </TooltipTrigger>
        <TooltipContent>{m.files_name_not_utf8()}</TooltipContent>
      </Tooltip>
    );
  return (
    <Button
      variant="link"
      size="sm"
      className="max-w-full justify-start px-0 text-foreground"
      onClick={() => actions.open(r)}
    >
      {label}
    </Button>
  );
}

function ActionsCell({ r }: { r: Row }) {
  const actions = useActions();
  if (r.invalidName) return null;
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        render={
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={m.files_actions()}
          />
        }
      >
        <MoreHorizontalIcon />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuItem onClick={() => actions.open(r)}>
          {r.dir ? <FolderIcon /> : <FileIcon />}
          {m.files_open()}
        </DropdownMenuItem>
        <DropdownMenuItem onClick={() => actions.download([r])}>
          <DownloadIcon />
          {m.files_download()}
        </DropdownMenuItem>
        <DropdownMenuItem onClick={() => actions.rename(r)}>
          <PencilIcon />
          {m.files_rename()}
        </DropdownMenuItem>
        <DropdownMenuSeparator />
        <DropdownMenuItem
          variant="destructive"
          onClick={() => actions.remove([r])}
        >
          <Trash2Icon />
          {m.files_delete()}
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

const columns = helper.columns([
  helper.display({
    id: "select",
    header: ({ table }) => (
      <Checkbox
        checked={table.getIsAllRowsSelected()}
        indeterminate={table.getIsSomeRowsSelected()}
        onCheckedChange={(v) => table.toggleAllRowsSelected(v)}
        aria-label={m.files_select_all()}
      />
    ),
    cell: ({ row }) => (
      <Checkbox
        checked={row.getIsSelected()}
        disabled={!row.getCanSelect()}
        onCheckedChange={(v) => row.toggleSelected(v)}
        aria-label={m.files_select({ name: row.original.name })}
      />
    ),
  }),
  helper.accessor("name", {
    header: ({ column }) => (
      <SortHeader
        label={m.files_name()}
        sorted={column.getIsSorted()}
        onClick={column.getToggleSortingHandler()}
      />
    ),
    cell: ({ row }) => <NameCell r={row.original} />,
  }),
  helper.accessor("size", {
    header: ({ column }) => (
      <SortHeader
        label={m.files_size()}
        sorted={column.getIsSorted()}
        onClick={column.getToggleSortingHandler()}
      />
    ),
    cell: ({ row }) =>
      row.original.dir ? "" : formatBytes(Number(row.original.size)),
  }),
  helper.accessor("modifiedAtUnixMs", {
    header: ({ column }) => (
      <SortHeader
        label={m.files_modified()}
        sorted={column.getIsSorted()}
        onClick={column.getToggleSortingHandler()}
      />
    ),
    cell: ({ row }) =>
      row.original.modifiedAtUnixMs
        ? formatTime(Number(row.original.modifiedAtUnixMs))
        : "",
  }),
  helper.display({
    id: "actions",
    cell: ({ row }) => <ActionsCell r={row.original} />,
  }),
]);

// 目录在前，其余按选中的列排序。
function sortRows(rows: Row[], sorting: SortingState): Row[] {
  const collator = new Intl.Collator(getLocale(), {
    numeric: true,
    sensitivity: "base",
  });
  const s = sorting[0] ?? { id: "name", desc: false };
  const sign = s.desc ? -1 : 1;
  const byName = (a: Row, b: Row) => collator.compare(a.name, b.name);
  return rows.toSorted((a, b) => {
    if (a.dir !== b.dir) return a.dir ? -1 : 1;
    let c = 0;
    if (s.id === "size") c = Number(a.size - b.size);
    else if (s.id === "modifiedAtUnixMs")
      c = Number(a.modifiedAtUnixMs - b.modifiedAtUnixMs);
    return sign * (c || byName(a, b));
  });
}

export function ToolButton({
  label,
  onClick,
  disabled,
  children,
}: {
  label: string;
  onClick?: () => void;
  disabled?: boolean;
  children: ReactNode;
}) {
  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <Button
            variant="outline"
            size="icon-sm"
            aria-label={label}
            onClick={onClick}
            disabled={disabled}
          />
        }
      >
        {children}
      </TooltipTrigger>
      <TooltipContent>{label}</TooltipContent>
    </Tooltip>
  );
}

function PathBreadcrumb({
  path,
  onNavigate,
}: {
  path: string;
  onNavigate: (p: string) => void;
}) {
  const segs = pathSegments(path);
  // 层级较深时只显示根与最后两级。
  const shown = segs.length > 3 ? segs.slice(-2) : segs;
  const link = (p: string, label: ReactNode) => (
    <BreadcrumbLink
      render={<button type="button" onClick={() => onNavigate(p)} />}
    >
      {label}
    </BreadcrumbLink>
  );
  return (
    <Breadcrumb className="min-w-0 flex-1">
      <BreadcrumbList className="flex-nowrap">
        <BreadcrumbItem>
          {segs.length ? link("/", "/") : <BreadcrumbPage>/</BreadcrumbPage>}
        </BreadcrumbItem>
        {segs.length > 3 && (
          <>
            <BreadcrumbSeparator />
            <BreadcrumbItem>
              <DropdownMenu>
                <DropdownMenuTrigger
                  render={
                    <Button variant="ghost" size="icon-sm" aria-label={path} />
                  }
                >
                  <BreadcrumbEllipsis />
                </DropdownMenuTrigger>
                <DropdownMenuContent align="start">
                  {segs.slice(0, -2).map((s) => (
                    <DropdownMenuItem
                      key={s.path}
                      onClick={() => onNavigate(s.path)}
                    >
                      {s.name}
                    </DropdownMenuItem>
                  ))}
                </DropdownMenuContent>
              </DropdownMenu>
            </BreadcrumbItem>
          </>
        )}
        {shown.map((s, i) => (
          <BreadcrumbItem key={s.path} className="min-w-0">
            <BreadcrumbSeparator />
            {i === shown.length - 1 ? (
              <BreadcrumbPage className="truncate">{s.name}</BreadcrumbPage>
            ) : (
              link(s.path, s.name)
            )}
          </BreadcrumbItem>
        ))}
      </BreadcrumbList>
    </Breadcrumb>
  );
}

export function FilesView({
  path,
  onNavigate,
  onOpenFile,
}: {
  path: string;
  onNavigate: (path: string) => void;
  onOpenFile: (path: string) => void;
}) {
  const { client, state } = usePortal();
  const fs = fsClient(client);
  const queue = transfers(client);
  const connected = state.rtc === "connected";
  const usable = useSyncExternalStore(
    useCallback((l: () => void) => fs.onUsable(l), [fs]),
    () => fs.isUsable(),
  );

  const [listing, setListing] = useState<Listing>({ status: "loading" });
  const [sorting, setSorting] = useState<SortingState>([
    { id: "name", desc: false },
  ]);
  const [rowSelection, setRowSelection] = useState<RowSelectionState>({});
  const [mkdirOpen, setMkdirOpen] = useState(false);
  const [renaming, setRenaming] = useState<Row | null>(null);
  const [deleting, setDeleting] = useState<Row[] | null>(null);
  const [deletingBusy, setDeletingBusy] = useState(false);
  const [dragging, setDragging] = useState(false);
  const [filter, setFilter] = useState("");
  const mobile = useIsMobile();
  const filesInput = useRef<HTMLInputElement>(null);
  const folderInput = useRef<HTMLInputElement>(null);

  // 每次 reload 变化（或变为可用）时重新拉取；quiet 的刷新不显示 Skeleton。
  const [reload, setReload] = useState(0);
  const load = useCallback((quiet = false) => {
    if (!quiet) setListing({ status: "loading" });
    setReload((n) => n + 1);
  }, []);
  useEffect(() => {
    if (!usable) return;
    let stale = false;
    fs.list(path).then(
      (d) => {
        if (stale) return;
        setListing({
          status: "ready",
          rows: d.entries.map((e) => ({
            ...e,
            path: joinPath(path, e.name),
            dir:
              e.kind === FileKind.DIRECTORY ||
              (e.kind === FileKind.SYMLINK && e.linkToDirectory),
          })),
        });
      },
      (e) => {
        if (!stale) setListing({ status: "error", message: fsErrorText(e) });
      },
    );
    return () => {
      stale = true;
    };
    // reload 只用来触发重新拉取。
    // oxlint-disable-next-line react/exhaustive-deps, react/exhaustive-effect-dependencies
  }, [fs, path, usable, reload]);

  // 上传到当前目录（或其子目录）完成后刷新。
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined;
    const prefix = path === "/" ? "/" : `${path}/`;
    const off = queue.onComplete((p) => {
      if (!p.startsWith(prefix)) return;
      clearTimeout(timer);
      timer = setTimeout(() => load(true), 300);
    });
    return () => {
      off();
      clearTimeout(timer);
    };
  }, [queue, path, load]);

  // 被过滤掉的行不参与全选、下载和删除（selected 只取自 rows）。
  const rows = useMemo(() => {
    if (listing.status !== "ready") return [];
    const q = filter.trim().toLowerCase();
    return sortRows(
      q
        ? listing.rows.filter((r) => r.name.toLowerCase().includes(q))
        : listing.rows,
      sorting,
    );
  }, [listing, sorting, filter]);

  const download = (items: Row[]) => startDownload(queue, items);

  const actions: Actions = {
    open: (r) => (r.dir ? onNavigate(r.path) : onOpenFile(r.path)),
    download,
    rename: (r) => setRenaming(r),
    remove: (rs) => setDeleting(rs),
  };

  const table = useTable({
    features,
    columns,
    data: rows,
    getRowId: (r) => r.name,
    manualSorting: true,
    enableSortingRemoval: false,
    enableRowSelection: (row) => !row.original.invalidName,
    state: { sorting, rowSelection },
    onSortingChange: setSorting,
    onRowSelectionChange: setRowSelection,
  });
  const selected = rows.filter((r) => rowSelection[r.name] && !r.invalidName);

  const upload = async (picked: Picked) => {
    if (picked.skipped)
      toast.warning(m.files_upload_skipped({ count: picked.skipped }));
    for (const d of picked.dirs) {
      await fs.mkdir(joinPath(path, d)).catch(() => {});
    }
    if (picked.files.length) {
      queue.upload(
        picked.files.map((f) => ({
          file: f.file,
          path: joinPath(path, f.rel),
        })),
      );
    } else if (picked.dirs.length) {
      load(true);
    }
  };

  const onDrop = (e: DragEvent) => {
    e.preventDefault();
    setDragging(false);
    if (!usable) return;
    const entries = dropEntries(e.dataTransfer);
    void collect(entries).then(upload, () =>
      toast.error(m.files_error_failed()),
    );
  };

  const onDragOver = (e: DragEvent) => {
    if (!e.dataTransfer.types.includes("Files")) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = usable ? "copy" : "none";
    if (usable) setDragging(true);
  };

  const confirmDelete = async () => {
    if (!deleting) return;
    setDeletingBusy(true);
    try {
      await fs.delete(deleting.map((r) => r.path));
      setDeleting(null);
      setRowSelection({});
    } catch (e) {
      toast.error(fsErrorText(e));
    } finally {
      setDeletingBusy(false);
      load(true);
    }
  };

  const parent = pathSegments(path).at(-2)?.path ?? "/";
  const folderName = pathSegments(path).at(-1)?.name ?? "/";

  let body: ReactNode;
  if (listing.status === "loading") {
    body = (
      <div className="flex flex-col gap-3 p-3">
        {Array.from({ length: 6 }, (_, i) => (
          <Skeleton key={i} className="h-8" />
        ))}
      </div>
    );
  } else if (listing.status === "error") {
    body = (
      <Empty>
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <FolderIcon />
          </EmptyMedia>
          <EmptyTitle>{m.files_load_failed()}</EmptyTitle>
          <EmptyDescription>{listing.message}</EmptyDescription>
        </EmptyHeader>
        <EmptyContent>
          <Button variant="outline" onClick={() => load()} disabled={!usable}>
            {m.retry()}
          </Button>
        </EmptyContent>
      </Empty>
    );
  } else if (!rows.length && listing.rows.length) {
    body = (
      <Empty>
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <SearchIcon />
          </EmptyMedia>
          <EmptyTitle>{m.files_filter_empty()}</EmptyTitle>
          <EmptyDescription>
            {m.files_filter_empty_description({ query: filter.trim() })}
          </EmptyDescription>
        </EmptyHeader>
        <EmptyContent>
          <Button variant="outline" onClick={() => setFilter("")}>
            {m.files_filter_clear()}
          </Button>
        </EmptyContent>
      </Empty>
    );
  } else if (!rows.length) {
    body = (
      <Empty>
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <FolderIcon />
          </EmptyMedia>
          <EmptyTitle>{m.files_empty()}</EmptyTitle>
          <EmptyDescription>{m.files_empty_description()}</EmptyDescription>
        </EmptyHeader>
      </Empty>
    );
  } else {
    body = (
      <Table density="compact">
        <TableHeader>
          {table.getHeaderGroups().map((g) => (
            <TableRow key={g.id}>
              {g.headers.map((h) => (
                <TableHead key={h.id} className={columnClass(h.column.id)}>
                  {h.isPlaceholder ? null : <table.FlexRender header={h} />}
                </TableHead>
              ))}
            </TableRow>
          ))}
        </TableHeader>
        <TableBody>
          {table.getRowModel().rows.map((row) => (
            <TableRow
              key={row.id}
              data-state={row.getIsSelected() ? "selected" : undefined}
              className="cursor-default"
              // 点空白处选中，双击打开；点在按钮、勾选框或行菜单（挂在 body 上）里的不算。
              onClick={(e) => {
                if (onBlank(e) && row.getCanSelect()) row.toggleSelected();
              }}
              onDoubleClick={(e) => {
                if (onBlank(e) && !row.original.invalidName)
                  actions.open(row.original);
              }}
            >
              {row.getAllCells().map((cell) => (
                <TableCell
                  key={cell.id}
                  className={columnClass(cell.column.id)}
                >
                  <table.FlexRender cell={cell} />
                </TableCell>
              ))}
            </TableRow>
          ))}
        </TableBody>
      </Table>
    );
  }

  const filterInput = (
    <InputGroup className="h-8 min-w-0 md:w-44">
      <InputGroupAddon>
        <SearchIcon />
      </InputGroupAddon>
      <InputGroupInput
        aria-label={m.files_filter()}
        placeholder={m.files_filter()}
        value={filter}
        onChange={(e) => setFilter(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === "Escape") setFilter("");
        }}
      />
      {filter && (
        <InputGroupAddon align="inline-end">
          <InputGroupButton
            size="icon-xs"
            aria-label={m.files_filter_clear()}
            onClick={() => setFilter("")}
          >
            <XIcon />
          </InputGroupButton>
        </InputGroupAddon>
      )}
    </InputGroup>
  );
  const uploadItems = (
    <>
      <DropdownMenuItem onClick={() => filesInput.current?.click()}>
        <FileIcon />
        {mobile ? m.files_upload_files_long() : m.files_upload_files()}
      </DropdownMenuItem>
      <DropdownMenuItem onClick={() => folderInput.current?.click()}>
        <FolderIcon />
        {mobile ? m.files_upload_folder_long() : m.files_upload_folder()}
      </DropdownMenuItem>
    </>
  );
  const upButton = (
    <ToolButton
      label={m.files_up()}
      onClick={() => onNavigate(parent)}
      disabled={path === "/"}
    >
      <FolderUpIcon />
    </ToolButton>
  );
  const refreshButton = (
    <ToolButton
      label={m.files_refresh()}
      onClick={() => load()}
      disabled={!usable}
    >
      {listing.status === "loading" && connected ? (
        <Spinner />
      ) : (
        <RefreshCwIcon />
      )}
    </ToolButton>
  );

  return (
    <ActionsContext.Provider value={actions}>
      <div className="flex min-h-0 flex-1 flex-col">
        <ViewToolbar>
          {mobile ? (
            <div className="flex-1" />
          ) : (
            <PathBreadcrumb path={path} onNavigate={onNavigate} />
          )}
          {selected.length > 0 && (
            <>
              <span className="text-sm whitespace-nowrap text-muted-foreground">
                {m.files_selected({ count: selected.length })}
              </span>
              <ButtonGroup>
                <ToolButton
                  label={m.files_download()}
                  onClick={() => download(selected)}
                  disabled={!usable}
                >
                  <DownloadIcon />
                </ToolButton>
                <ToolButton
                  label={m.files_delete()}
                  onClick={() => setDeleting(selected)}
                  disabled={!usable}
                >
                  <Trash2Icon />
                </ToolButton>
              </ButtonGroup>
            </>
          )}
          {!mobile && filterInput}
          <ButtonGroup>
            {!mobile && upButton}
            {!mobile && (
              <ToolButton
                label={m.files_new_folder()}
                onClick={() => setMkdirOpen(true)}
                disabled={!usable}
              >
                <FolderPlusIcon />
              </ToolButton>
            )}
            <DropdownMenu>
              <Tooltip>
                <TooltipTrigger
                  render={
                    <DropdownMenuTrigger
                      render={
                        <Button
                          variant="outline"
                          size="icon-sm"
                          aria-label={mobile ? m.files_add() : m.files_upload()}
                          disabled={!usable}
                        />
                      }
                    />
                  }
                >
                  {mobile ? <PlusIcon /> : <UploadIcon />}
                </TooltipTrigger>
                <TooltipContent>
                  {mobile ? m.files_add() : m.files_upload()}
                </TooltipContent>
              </Tooltip>
              <DropdownMenuContent align="end">
                {uploadItems}
                {mobile && (
                  <DropdownMenuItem onClick={() => setMkdirOpen(true)}>
                    <FolderPlusIcon />
                    {m.files_new_folder()}
                  </DropdownMenuItem>
                )}
              </DropdownMenuContent>
            </DropdownMenu>
            {refreshButton}
          </ButtonGroup>
        </ViewToolbar>
        {/* 顶栏在手机上放不下路径与过滤，单独一行。 */}
        {mobile && (
          <div className="flex shrink-0 items-center gap-2 border-b px-2 py-1.5">
            {upButton}
            <PathBreadcrumb path={path} onNavigate={onNavigate} />
            <div className="w-32 shrink-0">{filterInput}</div>
          </div>
        )}
        <div hidden>
          <input
            ref={filesInput}
            type="file"
            multiple
            hidden
            onChange={(e) => {
              if (e.target.files) void upload(fromFileList(e.target.files));
              e.target.value = "";
            }}
          />
          <input
            ref={folderInput}
            type="file"
            hidden
            {...{ webkitdirectory: "" }}
            onChange={(e) => {
              if (e.target.files) void upload(fromFileList(e.target.files));
              e.target.value = "";
            }}
          />
        </div>
        <div
          className="relative flex min-h-0 flex-1 flex-col overflow-auto"
          onDragOver={onDragOver}
          onDragLeave={(e) => {
            if (!e.currentTarget.contains(e.relatedTarget as Node | null))
              setDragging(false);
          }}
          onDrop={onDrop}
        >
          {body}
          {dragging && (
            <div className="pointer-events-none absolute inset-2 flex items-center justify-center rounded-2xl border-2 border-dashed border-primary bg-background/80">
              <p className="text-sm font-medium">
                {m.files_drop({ folder: folderName })}
              </p>
            </div>
          )}
        </div>
        <TransferList store={queue} />
        <NameDialog
          open={mkdirOpen}
          onOpenChange={setMkdirOpen}
          title={m.files_new_folder_title()}
          defaultName=""
          confirm={m.files_create()}
          onSubmit={async (name) => {
            try {
              await fs.mkdir(joinPath(path, name));
            } catch (e) {
              throw new Error(fsErrorText(e), { cause: e });
            }
            setMkdirOpen(false);
            load(true);
          }}
        />
        <NameDialog
          open={renaming !== null}
          onOpenChange={(o) => !o && setRenaming(null)}
          title={m.files_rename_title({ name: renaming?.name ?? "" })}
          defaultName={renaming?.name ?? ""}
          confirm={m.files_rename()}
          onSubmit={async (name) => {
            if (!renaming) return;
            if (name !== renaming.name) {
              try {
                await fs.rename(renaming.path, joinPath(path, name));
              } catch (e) {
                throw new Error(fsErrorText(e), { cause: e });
              }
            }
            setRenaming(null);
            setRowSelection({});
            load(true);
          }}
        />
        <AlertDialog
          open={deleting !== null}
          onOpenChange={(o) => !o && setDeleting(null)}
        >
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>
                {deleting?.length === 1
                  ? m.files_delete_title({ name: deleting[0].name })
                  : m.files_delete_many_title({ count: deleting?.length ?? 0 })}
              </AlertDialogTitle>
              <AlertDialogDescription>
                {m.files_delete_description()}
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel>{m.cancel()}</AlertDialogCancel>
              <AlertDialogAction
                variant="destructive"
                onClick={confirmDelete}
                disabled={deletingBusy}
              >
                {deletingBusy && <Spinner />}
                {m.files_delete()}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      </div>
    </ActionsContext.Provider>
  );
}

// 事件是否落在行内的空白处。
function onBlank(e: MouseEvent<HTMLElement>): boolean {
  const target = e.target as Element;
  return (
    e.currentTarget.contains(target) &&
    !target.closest("button, [role=checkbox]")
  );
}

// 窄屏隐藏大小与修改时间；勾选与操作列收窄。
function columnClass(id: string): string | undefined {
  switch (id) {
    case "select":
    case "actions":
      return "w-10";
    case "name":
      return "max-w-0 w-full";
    case "size":
      return "hidden whitespace-nowrap sm:table-cell";
    case "modifiedAtUnixMs":
      return "hidden whitespace-nowrap md:table-cell";
  }
}
