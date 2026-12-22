import { createFileRoute, Link, useNavigate } from "@tanstack/react-router";
import { useRef, useState } from "react";
import { InstallCommand } from "@/components/install-command";
import { JoinCodeForm } from "@/components/join-code-form";
import { NameForm } from "@/components/name-form";
import { CenteredPage } from "@/components/page";
import { PortalMark } from "@/components/portal-mark";
import { Button } from "@/components/ui/button";
import { Separator } from "@/components/ui/separator";
import { useTitle } from "@/hooks/use-title";
import { type JoinCode, resolveNameplate } from "@/lib/portal/client";
import { getClient } from "@/lib/portal/registry";
import { lastDisplayName } from "@/lib/portal/storage";
import { m } from "@/paraglide/messages.js";

export const Route = createFileRoute("/")({ component: Home });

// 首页：Host 的一行命令 + Join Code 输入。先解析编号，再填显示名（填过就直接用上次的），随后在 /p/$portalId 完成 CPace 与进入。
function Home() {
  const navigate = useNavigate();
  useTitle();
  const [joining, setJoining] = useState<{
    code: JoinCode;
    portalId: string;
  } | null>(null);

  // 解析过的编号：Beacon 解析一次就作废它，从填名字那步返回改密码时不能再解析。
  const resolved = useRef(new Map<string, string>());

  const enter = async (code: JoinCode, portalId: string, name: string) => {
    getClient(portalId).join(code, name);
    await navigate({ to: "/p/$portalId", params: { portalId } });
  };

  // 解析出 Portal 后：填过显示名就直接进入，否则先填名字。
  const proceed = async (code: JoinCode, portalId: string) => {
    const name = lastDisplayName();
    if (name) await enter(code, portalId, name);
    else setJoining({ code, portalId });
  };

  const resolve = async (code: JoinCode) => {
    const cached = resolved.current.get(code.nameplate);
    if (cached) {
      await proceed(code, cached);
      return null;
    }
    const r = await resolveNameplate(code.nameplate);
    if ("portalId" in r) {
      resolved.current.set(code.nameplate, r.portalId);
      await proceed(code, r.portalId);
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
          onBack={() => setJoining(null)}
          onSubmit={(name) => enter(joining.code, joining.portalId, name)}
        />
      ) : (
        <>
          <div className="flex flex-col gap-3">
            <PortalMark className="size-8" />
            <h1 className="text-2xl font-semibold">{m.app_name()}</h1>
            <p className="text-muted-foreground">{m.home_tagline()}</p>
          </div>
          {/* 手机不能当 Host，Join Code 放在前面。 */}
          <div className="flex flex-col-reverse gap-6 md:flex-col">
            <section className="flex flex-col gap-3">
              <h2 className="text-sm font-medium">{m.home_open_title()}</h2>
              <InstallCommand />
            </section>
            <Separator />
            <JoinCodeForm onSubmit={resolve} />
          </div>
        </>
      )}
    </CenteredPage>
  );
}
