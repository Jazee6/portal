import {
  AudioBitRate,
  BitRateCap,
  Degradation,
  EncodeBuffer,
  FrameRateCap,
} from "@portal/proto/control";
import { InfoIcon } from "lucide-react";
import { useState, useSyncExternalStore } from "react";
import { toast } from "sonner";
import { usePortal } from "@/components/portal-context";
import { SettingSelect } from "@/components/setting-select";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { FieldGroup, FieldLegend, FieldSet } from "@/components/ui/field";
import { useCoarsePointer } from "@/hooks/use-media-query";
import type { CodecPreference } from "@/lib/portal/codecs";
import { desktop, presetCaps } from "@/lib/portal/desktop";
import type { EncodeSettings } from "@/lib/portal/stream-mode";
import type { TouchMode } from "@/lib/portal/touch";
import {
  type ImeMode,
  imePreference,
  touchModePreference,
  usePreference,
} from "@/lib/preferences";
import { m } from "@/paraglide/messages.js";

function codecDescription(
  p: CodecPreference,
  av1: boolean | null,
  hevc: boolean | null,
): string {
  switch (p) {
    case "auto":
      return av1 === false && hevc === false
        ? m.desktop_codec_auto_unsupported()
        : m.desktop_codec_auto_description();
    case "av1":
    case "hevc":
      return (p === "av1" ? av1 : hevc) === false
        ? m.desktop_codec_prefer_unsupported()
        : m.desktop_codec_prefer_description();
    case "h264":
      return m.desktop_codec_h264_description();
  }
}

// Desktop 的设置。编码侧只有 Driver 能改（其他人只读显示），接收侧、编码偏好与输入每个 Controller 自己改。
export function DesktopSettings() {
  const { client, state } = usePortal();
  const store = desktop(client);
  const snap = useSyncExternalStore(store.subscribe, store.getSnapshot);
  const ime = usePreference(imePreference);
  const touchMode = usePreference(touchModePreference);
  const coarse = useCoarsePointer();
  const [busy, setBusy] = useState(false);

  const { stream, receive } = snap;
  const caps = presetCaps(snap);
  const highQuality = snap.highQualityHost;
  const webcodecs = snap.webcodecs === true && snap.webcodecsHost;
  const canSet = !!state.driver?.you && state.rtc === "connected";
  const encodeOff = !canSet || busy;

  const run = async (f: () => Promise<void>) => {
    setBusy(true);
    try {
      await f();
    } catch {
      toast.error(m.desktop_request_failed());
    } finally {
      setBusy(false);
    }
  };
  const setEncode = (patch: Partial<EncodeSettings>) => {
    if (stream)
      void run(() => store.setStreamSettings({ ...stream, ...patch }));
  };

  return (
    <FieldGroup>
      <FieldSet>
        <FieldLegend variant="label" className="text-muted-foreground">
          {m.settings_video()}
        </FieldLegend>
        {!canSet && (
          <Alert>
            <InfoIcon />
            <AlertDescription>
              {m.desktop_stream_driver_only()}
            </AlertDescription>
          </Alert>
        )}
        <SettingSelect<CodecPreference>
          label={m.desktop_codec()}
          description={codecDescription(
            snap.codecPreference,
            snap.av1,
            snap.hevcSdr,
          )}
          value={snap.codecPreference}
          onChange={(p) => store.setCodecPreference(p)}
          options={[
            ["auto", m.desktop_codec_auto()],
            ["av1", m.desktop_codec_av1()],
            ["hevc", m.desktop_codec_hevc()],
            ["h264", m.desktop_codec_h264()],
          ]}
        />
        {/* Host 没有推送过模式（旧版）时没有这些单项。 */}
        {stream && (
          <>
            <SettingSelect
              label={m.desktop_frame_rate_cap()}
              disabled={encodeOff}
              value={String(stream.frameRateCap)}
              onChange={(s) => setEncode({ frameRateCap: Number(s) })}
              options={[
                [
                  String(FrameRateCap.STANDARD),
                  m.desktop_frame_rate_standard(),
                ],
                [String(FrameRateCap.HIGH), m.desktop_frame_rate_high()],
              ]}
            />
            <SettingSelect
              label={m.desktop_encode_buffer()}
              disabled={encodeOff}
              value={String(stream.encodeBuffer)}
              onChange={(s) => setEncode({ encodeBuffer: Number(s) })}
              options={[
                [
                  String(EncodeBuffer.DEFAULT),
                  m.desktop_encode_buffer_default(),
                ],
                [
                  String(EncodeBuffer.ONE_FRAME),
                  m.desktop_encode_buffer_one_frame(),
                ],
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
              <SettingSelect
                label={m.desktop_bit_rate_cap()}
                disabled={encodeOff}
                value={String(stream.bitRateCap)}
                onChange={(s) => setEncode({ bitRateCap: Number(s) })}
                options={[
                  [String(BitRateCap.STANDARD), m.desktop_bit_rate_standard()],
                  [String(BitRateCap.DOUBLE), m.desktop_bit_rate_double()],
                ]}
              />
            )}
            {highQuality && (
              <SettingSelect
                label={m.desktop_degradation()}
                disabled={encodeOff}
                value={String(stream.degradation)}
                onChange={(s) => setEncode({ degradation: Number(s) })}
                options={[
                  [
                    String(Degradation.STANDARD),
                    m.desktop_degradation_standard(),
                  ],
                  [
                    String(Degradation.KEEP_RESOLUTION),
                    m.desktop_degradation_keep_resolution(),
                  ],
                ]}
              />
            )}
            {(caps.chroma444 || stream.chroma444) && (
              <SettingSelect
                label={m.desktop_chroma444()}
                disabled={encodeOff}
                value={stream.chroma444 ? "on" : "off"}
                onChange={(s) => setEncode({ chroma444: s === "on" })}
                options={[
                  ["off", m.desktop_chroma444_off()],
                  ["on", m.desktop_chroma444_on()],
                ]}
              />
            )}
            {(caps.hdr || stream.hdr) && (
              <SettingSelect
                label={m.desktop_hdr()}
                disabled={encodeOff}
                value={stream.hdr ? "auto" : "off"}
                onChange={(s) => setEncode({ hdr: s === "auto" })}
                options={[
                  ["off", m.desktop_hdr_off()],
                  ["auto", m.desktop_hdr_auto()],
                ]}
              />
            )}
            <SettingSelect
              label={m.desktop_jitter_buffer()}
              // 路径 B 截取的帧不经过浏览器的抖动缓冲，这一项不起作用。
              disabled={receive.webcodecs}
              value={receive.lowLatencyJitter ? "low" : "default"}
              onChange={(s) =>
                store.setReceive({ ...receive, lowLatencyJitter: s === "low" })
              }
              options={[
                ["default", m.desktop_jitter_buffer_default()],
                ["low", m.desktop_jitter_buffer_low()],
              ]}
            />
            {(webcodecs || receive.webcodecs) && (
              <SettingSelect
                label={m.desktop_receive_path()}
                value={receive.webcodecs ? "webcodecs" : "video"}
                onChange={(s) =>
                  store.setReceive({ ...receive, webcodecs: s === "webcodecs" })
                }
                options={[
                  ["video", m.desktop_receive_path_video()],
                  ["webcodecs", m.desktop_receive_path_webcodecs()],
                ]}
              />
            )}
          </>
        )}
      </FieldSet>
      {stream && snap.audioHost && (
        <FieldSet>
          <FieldLegend variant="label" className="text-muted-foreground">
            {m.settings_audio()}
          </FieldLegend>
          <SettingSelect
            label={m.desktop_audio_bit_rate()}
            disabled={encodeOff}
            value={String(snap.audioBitRate)}
            onChange={(s) => void run(() => store.setAudioBitRate(Number(s)))}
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
        </FieldSet>
      )}
      <FieldSet>
        <FieldLegend variant="label" className="text-muted-foreground">
          {m.settings_input()}
        </FieldLegend>
        {coarse ? (
          <SettingSelect<TouchMode>
            label={m.settings_touch()}
            value={touchMode}
            onChange={touchModePreference.set}
            options={[
              ["trackpad", m.desktop_touch_trackpad()],
              ["direct", m.desktop_touch_direct()],
            ]}
          />
        ) : (
          <SettingSelect<ImeMode>
            label={m.desktop_ime()}
            value={ime}
            onChange={imePreference.set}
            options={[
              ["host", m.desktop_ime_host()],
              ["local", m.desktop_ime_local()],
            ]}
          />
        )}
      </FieldSet>
    </FieldGroup>
  );
}
