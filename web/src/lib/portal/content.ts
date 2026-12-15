// 把 Host 上的文件整个读进内存（预览、编辑），以及把编辑后的内容写回去。
// 不经过传输队列：不显示在传输列表里，也不自动重试。线上格式见 fs.proto。
import { create } from "@bufbuild/protobuf";
import { sha256 } from "@noble/hashes/sha2.js";
import { ErrorCode } from "@portal/proto/common";
import {
  type FileEntry,
  type FileVersion,
  FileVersionSchema,
  type TransferFinished,
} from "@portal/proto/fs";
import { RequestError } from "./client";
import { type FsClient, FsError } from "./files";
import { closeChannel, drain, LOW_WATER, send } from "./transfers";

const noop = () => {};

// 文件超过读取上限。
export class TooLargeError extends Error {
  constructor(readonly size: number) {
    super(`file is ${size} bytes`);
    this.name = "TooLargeError";
  }
}

export interface FileContent {
  bytes: Uint8Array;
  version: FileVersion;
}

// readFile 读取整个文件。超过 maxBytes 时抛出 TooLargeError；signal 中止时取消传输。
export async function readFile(
  fs: FsClient,
  path: string,
  maxBytes: number,
  signal?: AbortSignal,
): Promise<FileContent> {
  signal?.throwIfAborted();
  const opened = await fs.downloadOpen({ path });
  const id = opened.transferId;
  if (opened.archive) {
    fs.cancel(id);
    throw new FsError(ErrorCode.IS_A_DIRECTORY);
  }
  const size = Number(opened.size);
  if (size > maxBytes) {
    fs.cancel(id);
    throw new TooLargeError(size);
  }
  const version = create(FileVersionSchema, {
    size: opened.size,
    modifiedAtUnixMs: opened.modifiedAtUnixMs,
  });
  let finished: TransferFinished | null = null;
  let check = noop;
  const off = fs.onFinished((f) => {
    if (f.transferId !== id) return;
    finished = f;
    check();
  });
  let dc: RTCDataChannel | null = null;
  try {
    // 已中止也要告诉 Host，否则它那边的下载要等超时才释放。
    if (signal?.aborted) {
      fs.cancel(id);
      throw signal.reason;
    }
    dc = await fs.openTransfer(id);
    // 打开期间中止了：之后再注册的 abort 监听不会触发。
    if (signal?.aborted) {
      fs.cancel(id);
      throw signal.reason;
    }
    const ch = dc;
    const bytes = new Uint8Array(size);
    let received = 0;
    await new Promise<void>((resolve, reject) => {
      let closeTimer: ReturnType<typeof setTimeout> | undefined;
      const settle = (err?: unknown) => {
        clearTimeout(closeTimer);
        signal?.removeEventListener("abort", abort);
        if (err === undefined) resolve();
        else reject(err);
      };
      const abort = () => {
        fs.cancel(id);
        settle(signal?.reason);
      };
      check = () => {
        const f = finished as TransferFinished | null;
        if (!f) return;
        // Host 报错时不必等数据收齐（它可能已经中途关了通道）。
        if (f.error) return settle(new FsError(f.error.code, f.error.message));
        if (received < Number(f.bytes)) return;
        if (received !== size) settle(new FsError(ErrorCode.FILE_CHANGED));
        else settle();
      };
      signal?.addEventListener("abort", abort, { once: true });
      ch.addEventListener("message", (e) => {
        if (!(e.data instanceof ArrayBuffer)) return;
        const b = new Uint8Array(e.data);
        if (received + b.length > size) {
          settle(new FsError(ErrorCode.FILE_CHANGED));
          return;
        }
        bytes.set(b, received);
        received += b.length;
        check();
      });
      // TransferFinished 走 fs 通道，可能晚于 file 通道关闭到达：稍等再判断。
      ch.addEventListener("close", () => {
        closeTimer = setTimeout(
          () => settle(new RequestError("disconnected")),
          3000,
        );
        check();
      });
      check();
    });
    return { bytes, version };
  } finally {
    off();
    closeChannel(dc);
  }
}

// saveFile 用 data 覆盖文件。带 expected 时 Host 核对文件仍是这个版本，否则抛出
// FsError(FILE_CHANGED)；不带时直接覆盖（不存在则创建）。返回保存后的 FileEntry（新版本）。
export async function saveFile(
  fs: FsClient,
  path: string,
  data: Uint8Array,
  expected?: FileVersion,
): Promise<FileEntry> {
  const sum = sha256(data);
  const opened = await fs.uploadOpen({
    path,
    size: BigInt(data.length),
    overwrite: !expected,
    expected,
  });
  let dc: RTCDataChannel | null = null;
  try {
    if (data.length) {
      dc = await fs.openTransfer(opened.transferId);
      // 默认阈值 0：每次都要等发送缓冲清空，吞吐会抖。
      dc.bufferedAmountLowThreshold = LOW_WATER;
      const max = fs.maxMessageSize();
      for (let o = 0; o < data.length; o += max) {
        await drain(dc);
        send(dc, data.subarray(o, o + max));
      }
    }
    return await fs.uploadCommit(opened.transferId, sum);
  } catch (e) {
    fs.cancel(opened.transferId);
    throw e;
  } finally {
    closeChannel(dc);
  }
}

// versionOf 取 FileEntry 的版本。
export function versionOf(e: FileEntry): FileVersion {
  return create(FileVersionSchema, {
    size: e.size,
    modifiedAtUnixMs: e.modifiedAtUnixMs,
  });
}
