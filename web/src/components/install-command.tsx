import { CopyIcon } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { m } from "@/paraglide/messages.js";

const commands = {
  unix: `curl -fsSL ${location.origin}/run | sh`,
  windows: `irm ${location.origin}/run.ps1 | iex`,
};
type Os = keyof typeof commands;

function copy(command: string) {
  // 非 HTTPS 的自部署没有 navigator.clipboard；也可能拒绝了剪贴板权限。
  const clip = navigator.clipboard as Clipboard | undefined;
  if (!clip) return void toast.error(m.copy_failed());
  clip.writeText(command).then(
    () => toast.success(m.copied()),
    () => toast.error(m.copy_failed()),
  );
}

// Host 运行 Portal 的一行命令（docs/architecture.md §3）。默认选中访问者的系统，也可以换成另一台机器的。
export function InstallCommand() {
  const [os, setOs] = useState<Os>(
    navigator.userAgent.includes("Windows") ? "windows" : "unix",
  );
  return (
    <Tabs value={os} onValueChange={(v) => setOs(v as Os)}>
      <TabsList>
        <TabsTrigger value="unix">macOS / Linux</TabsTrigger>
        <TabsTrigger value="windows">Windows</TabsTrigger>
      </TabsList>
      {(Object.keys(commands) as Os[]).map((k) => (
        <TabsContent
          key={k}
          value={k}
          className="flex items-center gap-2 rounded-2xl bg-muted py-1.5 pr-1.5 pl-3"
        >
          {/* 放不下时换行，不截断。 */}
          <code className="min-w-0 flex-1 font-mono text-sm wrap-break-word select-all">
            {commands[k]}
          </code>
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={m.copy()}
            onClick={() => copy(commands[k])}
          >
            <CopyIcon />
          </Button>
        </TabsContent>
      ))}
    </Tabs>
  );
}
