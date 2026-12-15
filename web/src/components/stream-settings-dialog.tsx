import {
  AudioBitRate,
  BitRateCap,
  Degradation,
  EncodeBuffer,
  FrameRateCap,
} from "@portal/proto/control";
import { useId, useState } from "react";
import { toast } from "sonner";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import {
  Drawer,
  DrawerContent,
  DrawerHeader,
  DrawerTitle,
} from "@/components/ui/drawer";
import {
  Field,
  FieldDescription,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "@/components/ui/field";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { useIsMobile } from "@/hooks/use-mobile";
import type { Desktop } from "@/lib/portal/desktop";
import type { EncodeSettings, ReceiveSettings } from "@/lib/portal/stream-mode";
import { m } from "@/paraglide/messages.js";

// 模式的单项面板。编码侧只有 Driver 能改（其他人只读显示），接收侧每个 Controller 自己改。改动立即生效。
// 桌面端为 Dialog，移动端为 Drawer。
export function StreamSettingsDialog({
  open,
  onOpenChange,
  store,
  stream,
  receive,
  canSet,
  webcodecs,
  highQuality,
  chroma444,
  hdr,
  audio,
  audioBitRate,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  store: Desktop;
  stream: EncodeSettings;
  receive: ReceiveSettings;
  canSet: boolean;
  // 接收路径 B 可选（浏览器与 Host 都支持）。
  webcodecs: boolean;
  // Host 支持高画质的单项（约 0.5 秒的编码缓冲、码率上限、带宽不足时）。
  highQuality: boolean;
  // Host 支持 4:4:4 色度补清。
  chroma444: boolean;
  // Host 支持 HDR。
  hdr: boolean;
  // Host 转发 System Audio；audioBitRate 是它的码率上限。
  audio: boolean;
  audioBitRate: AudioBitRate;
}) {
  const mobile = useIsMobile();
  const body = (
    <StreamSettingsForm
      store={store}
      stream={stream}
      receive={receive}
      canSet={canSet}
      webcodecs={webcodecs}
      highQuality={highQuality}
      chroma444={chroma444}
      hdr={hdr}
      audio={audio}
      audioBitRate={audioBitRate}
      // 选项多时（高画质、4:4:4、HDR、System Audio、WebCodecs 都可用）超出屏幕高度：表单自己滚动。
      className={
        mobile
          ? "min-h-0 flex-1 overflow-y-auto px-4 pb-6"
          : "-mx-6 min-h-0 overflow-y-auto px-6"
      }
    />
  );
  if (mobile) {
    return (
      <Drawer open={open} onOpenChange={onOpenChange}>
        <DrawerContent>
          <DrawerHeader>
            <DrawerTitle>{m.desktop_stream_settings()}</DrawerTitle>
          </DrawerHeader>
          {body}
        </DrawerContent>
      </Drawer>
    );
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[85svh] grid-rows-[auto_minmax(0,1fr)]">
        <DialogHeader>
          <DialogTitle>{m.desktop_stream_settings()}</DialogTitle>
        </DialogHeader>
        {body}
      </DialogContent>
    </Dialog>
  );
}

function StreamSettingsForm({
  store,
  stream,
  receive,
  canSet,
  webcodecs,
  highQuality,
  chroma444,
  hdr,
  audio,
  audioBitRate,
  className,
}: {
  store: Desktop;
  stream: EncodeSettings;
  receive: ReceiveSettings;
  canSet: boolean;
  webcodecs: boolean;
  highQuality: boolean;
  chroma444: boolean;
  hdr: boolean;
  audio: boolean;
  audioBitRate: AudioBitRate;
  className?: string;
}) {
  const [busy, setBusy] = useState(false);
  const setEncode = async (patch: Partial<EncodeSettings>) => {
    setBusy(true);
    try {
      await store.setStreamSettings({ ...stream, ...patch });
    } catch {
      toast.error(m.desktop_request_failed());
    } finally {
      setBusy(false);
    }
  };
  const setAudioBitRate = async (r: AudioBitRate) => {
    setBusy(true);
    try {
      await store.setAudioBitRate(r);
    } catch {
      toast.error(m.desktop_request_failed());
    } finally {
      setBusy(false);
    }
  };
  const encodeOff = !canSet || busy;
  return (
    <FieldGroup className={className}>
      <Choice
        legend={m.desktop_frame_rate_cap()}
        description={canSet ? undefined : m.desktop_stream_driver_only()}
        disabled={encodeOff}
        value={String(stream.frameRateCap)}
        onChange={(v) => void setEncode({ frameRateCap: Number(v) })}
        options={[
          [String(FrameRateCap.STANDARD), m.desktop_frame_rate_standard()],
          [String(FrameRateCap.HIGH), m.desktop_frame_rate_high()],
        ]}
      />
      <Choice
        legend={m.desktop_encode_buffer()}
        description={canSet ? undefined : m.desktop_stream_driver_only()}
        disabled={encodeOff}
        value={String(stream.encodeBuffer)}
        onChange={(v) => void setEncode({ encodeBuffer: Number(v) })}
        options={[
          [String(EncodeBuffer.DEFAULT), m.desktop_encode_buffer_default()],
          [String(EncodeBuffer.ONE_FRAME), m.desktop_encode_buffer_one_frame()],
          ...(highQuality
            ? ([
                [
                  String(EncodeBuffer.HALF_SECOND),
                  m.desktop_encode_buffer_half_second(),
                ],
              ] as [string, string][])
            : []),
        ]}
      />
      {highQuality && (
        <Choice
          legend={m.desktop_bit_rate_cap()}
          description={canSet ? undefined : m.desktop_stream_driver_only()}
          disabled={encodeOff}
          value={String(stream.bitRateCap)}
          onChange={(v) => void setEncode({ bitRateCap: Number(v) })}
          options={[
            [String(BitRateCap.STANDARD), m.desktop_bit_rate_standard()],
            [String(BitRateCap.DOUBLE), m.desktop_bit_rate_double()],
          ]}
        />
      )}
      {highQuality && (
        <Choice
          legend={m.desktop_degradation()}
          description={canSet ? undefined : m.desktop_stream_driver_only()}
          disabled={encodeOff}
          value={String(stream.degradation)}
          onChange={(v) => void setEncode({ degradation: Number(v) })}
          options={[
            [String(Degradation.STANDARD), m.desktop_degradation_standard()],
            [
              String(Degradation.KEEP_RESOLUTION),
              m.desktop_degradation_keep_resolution(),
            ],
          ]}
        />
      )}
      {(chroma444 || stream.chroma444) && (
        <Choice
          legend={m.desktop_chroma444()}
          description={canSet ? undefined : m.desktop_stream_driver_only()}
          disabled={encodeOff}
          value={stream.chroma444 ? "on" : "off"}
          onChange={(v) => void setEncode({ chroma444: v === "on" })}
          options={[
            ["off", m.desktop_chroma444_off()],
            ["on", m.desktop_chroma444_on()],
          ]}
        />
      )}
      {(hdr || stream.hdr) && (
        <Choice
          legend={m.desktop_hdr()}
          description={canSet ? undefined : m.desktop_stream_driver_only()}
          disabled={encodeOff}
          value={stream.hdr ? "auto" : "off"}
          onChange={(v) => void setEncode({ hdr: v === "auto" })}
          options={[
            ["off", m.desktop_hdr_off()],
            ["auto", m.desktop_hdr_auto()],
          ]}
        />
      )}
      {audio && (
        <Choice
          legend={m.desktop_audio_bit_rate()}
          description={canSet ? undefined : m.desktop_stream_driver_only()}
          disabled={encodeOff}
          value={String(audioBitRate)}
          onChange={(v) => void setAudioBitRate(Number(v))}
          options={[
            [
              String(AudioBitRate.AUDIO_BIT_RATE_64K),
              m.desktop_audio_bit_rate_64(),
            ],
            [
              String(AudioBitRate.AUDIO_BIT_RATE_96K),
              m.desktop_audio_bit_rate_96(),
            ],
            [
              String(AudioBitRate.AUDIO_BIT_RATE_160K),
              m.desktop_audio_bit_rate_160(),
            ],
          ]}
        />
      )}
      <Choice
        legend={m.desktop_jitter_buffer()}
        // 路径 B 截取的帧不经过浏览器的抖动缓冲，这一项不起作用。
        disabled={receive.webcodecs}
        value={receive.lowLatencyJitter ? "low" : "default"}
        onChange={(v) =>
          store.setReceive({ ...receive, lowLatencyJitter: v === "low" })
        }
        options={[
          ["default", m.desktop_jitter_buffer_default()],
          ["low", m.desktop_jitter_buffer_low()],
        ]}
      />
      {(webcodecs || receive.webcodecs) && (
        <Choice
          legend={m.desktop_receive_path()}
          value={receive.webcodecs ? "webcodecs" : "video"}
          onChange={(v) =>
            store.setReceive({ ...receive, webcodecs: v === "webcodecs" })
          }
          options={[
            ["video", m.desktop_receive_path_video()],
            ["webcodecs", m.desktop_receive_path_webcodecs()],
          ]}
        />
      )}
    </FieldGroup>
  );
}

function Choice({
  legend,
  description,
  disabled,
  value,
  onChange,
  options,
}: {
  legend: string;
  description?: string;
  disabled?: boolean;
  value: string;
  onChange: (value: string) => void;
  options: [value: string, label: string][];
}) {
  const id = useId();
  return (
    <FieldSet>
      <FieldLegend variant="label">{legend}</FieldLegend>
      {description && <FieldDescription>{description}</FieldDescription>}
      <RadioGroup
        value={value}
        onValueChange={(v) => onChange(String(v))}
        disabled={disabled}
      >
        {options.map(([v, label]) => (
          <Field key={v} orientation="horizontal" data-disabled={disabled}>
            <RadioGroupItem value={v} id={`${id}-${v}`} />
            <FieldLabel htmlFor={`${id}-${v}`} className="font-normal">
              {label}
            </FieldLabel>
          </Field>
        ))}
      </RadioGroup>
    </FieldSet>
  );
}
