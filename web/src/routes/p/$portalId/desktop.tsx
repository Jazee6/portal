import { Capability } from "@portal/proto/common";
import { createFileRoute } from "@tanstack/react-router";
import { DesktopView } from "@/components/desktop-view";
import { usePortal } from "@/components/portal-context";
import { ViewPlaceholder, viewAvailable } from "@/components/workspace";

export const Route = createFileRoute("/p/$portalId/desktop")({
  component: DesktopPage,
});

function DesktopPage() {
  const { state } = usePortal();
  if (!viewAvailable(state, Capability.DESKTOP)) {
    return <ViewPlaceholder capability={Capability.DESKTOP} />;
  }
  return <DesktopView />;
}
