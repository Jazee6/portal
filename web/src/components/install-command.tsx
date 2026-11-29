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
          onClick={() =>
            navigator.clipboard
              .writeText(command)
              .then(() => toast.success(m.copied()))
          }
        >
          <CopyIcon />
        </InputGroupButton>
      </InputGroupAddon>
    </InputGroup>
  );
}
