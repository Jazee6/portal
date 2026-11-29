import { AccessLevel, Capability } from "@portal/proto/common";
import { m } from "@/paraglide/messages.js";

export function capabilityName(c: Capability): string {
  switch (c) {
    case Capability.DESKTOP:
      return m.capability_desktop();
    case Capability.SHELL:
      return m.capability_shell();
    case Capability.FILES:
      return m.capability_files();
    default:
      return "";
  }
}

export function accessName(a: AccessLevel): string {
  return a === AccessLevel.FULL ? m.access_full() : m.access_view();
}
