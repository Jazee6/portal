import { CopyIcon } from "lucide-react";
import { toast } from "sonner";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group";
import { m } from "@/paraglide/messages.js";

// Host 运行 Portal 的一行命令（docs/architecture.md §3），按访问者的系统显示。
export function InstallCommand() {
  const windows = navigator.userAgent.includes("Windows");
  const command = windows
    ? `irm ${location.origin}/run.ps1 | iex`
    : `curl -fsSL ${location.origin}/run | sh`;
  return (
    <InputGroup>
      <InputGroupInput readOnly value={command} className="font-mono" />
      <InputGroupAddon align="inline-end">
        <InputGroupButton
          size="icon-xs"
          aria-label={m.copy()}
          onClick={() => {
            // 非 HTTPS 的自部署没有 navigator.clipboard；也可能拒绝了剪贴板权限。
            const clip = navigator.clipboard as Clipboard | undefined;
            if (!clip) return void toast.error(m.copy_failed());
            clip.writeText(command).then(
              () => toast.success(m.copied()),
              () => toast.error(m.copy_failed()),
            );
          }}
        >
          <CopyIcon />
        </InputGroupButton>
      </InputGroupAddon>
    </InputGroup>
  );
}
