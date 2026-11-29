import { Capability } from "@portal/proto/common";
import { createFileRoute } from "@tanstack/react-router";
import { ViewPlaceholder } from "@/components/workspace";

export const Route = createFileRoute("/p/$portalId/desktop")({
  component: () => <ViewPlaceholder capability={Capability.DESKTOP} />,
});
