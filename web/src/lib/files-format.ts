import { ErrorCode } from "@portal/proto/common";
import { RequestError } from "@/lib/portal/client";
import { FsError } from "@/lib/portal/files";
import { m } from "@/paraglide/messages.js";
import { getLocale } from "@/paraglide/runtime.js";

const UNITS = ["byte", "kilobyte", "megabyte", "gigabyte", "terabyte"] as const;

export function formatBytes(n: number): string {
  let i = 0;
  while (n >= 1024 && i < UNITS.length - 1) {
    n /= 1024;
    i++;
  }
  return new Intl.NumberFormat(getLocale(), {
    style: "unit",
    unit: UNITS[i],
    unitDisplay: "short",
    maximumFractionDigits: i === 0 ? 0 : 1,
  }).format(n);
}

export function formatTime(ms: number): string {
  return new Intl.DateTimeFormat(getLocale(), {
    dateStyle: "medium",
    timeStyle: "short",
  }).format(ms);
}

export function errorText(code: ErrorCode | undefined): string {
  switch (code) {
    case ErrorCode.NOT_FOUND:
      return m.files_error_not_found();
    case ErrorCode.ALREADY_EXISTS:
    case ErrorCode.IS_A_DIRECTORY:
      return m.files_error_exists();
    case ErrorCode.PERMISSION_DENIED:
      return m.files_error_permission();
    case ErrorCode.OUTSIDE_ROOT:
      return m.files_error_outside_root();
    case ErrorCode.NOT_A_DIRECTORY:
      return m.files_error_not_a_directory();
    case ErrorCode.CHECKSUM_MISMATCH:
      return m.files_error_checksum();
    case ErrorCode.FILE_CHANGED:
      return m.files_error_changed();
    case ErrorCode.RATE_LIMITED:
      return m.files_error_busy();
    default:
      return m.files_error_failed();
  }
}

export function fsErrorText(e: unknown): string {
  if (e instanceof RequestError) return m.files_error_disconnected();
  return errorText(e instanceof FsError ? e.code : undefined);
}
