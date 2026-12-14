import { createFileRoute, Link, useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { InstallCommand } from "@/components/install-command";
import { JoinCodeForm } from "@/components/join-code-form";
import { NameForm } from "@/components/name-form";
import { CenteredPage } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Separator } from "@/components/ui/separator";
import { type JoinCode, resolveNameplate } from "@/lib/portal/client";
import { getClient } from "@/lib/portal/registry";
import { lastDisplayName } from "@/lib/portal/storage";
import { m } from "@/paraglide/messages.js";

export const Route = createFileRoute("/")({ component: Home });

// 首页：Host 的一行命令 + Join Code 输入。先解析编号，再填显示名，随后在 /p/$portalId 完成 CPace 与进入。
function Home() {
  const navigate = useNavigate();
  const [joining, setJoining] = useState<{
    code: JoinCode;
    portalId: string;
  } | null>(null);

  const resolve = async (code: JoinCode) => {
    const r = await resolveNameplate(code.nameplate);
    if ("portalId" in r) {
      setJoining({ code, portalId: r.portalId });
      return null;
    }
    if (r.error === "rateLimited") return m.join_rate_limited();
    if (r.error === "joinInvalid") return m.join_invalid();
    return m.join_network();
  };

  return (
    <CenteredPage
      actions={
        <Button
          variant="ghost"
          size="sm"
          nativeButton={false}
          render={<Link to="/docs" />}
        >
          {m.docs()}
        </Button>
      }
    >
      {joining ? (
        <NameForm
          defaultName={lastDisplayName()}
          onBack={() => setJoining(null)}
          onSubmit={async (name) => {
            getClient(joining.portalId).join(joining.code, name);
            await navigate({
              to: "/p/$portalId",
              params: { portalId: joining.portalId },
            });
          }}
        />
      ) : (
        <>
          <div className="flex flex-col gap-3">
            <h1 className="text-2xl font-semibold">{m.app_name()}</h1>
            <p className="text-muted-foreground">{m.home_tagline()}</p>
            <InstallCommand />
          </div>
          <Separator />
          <JoinCodeForm onSubmit={resolve} />
        </>
      )}
    </CenteredPage>
  );
}
