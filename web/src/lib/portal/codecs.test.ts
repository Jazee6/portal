import { VideoCodec } from "@portal/proto/control";
import { describe, expect, it } from "vitest";
import {
  av1Supported,
  codecLabel,
  inboundVideoCodec,
  reportedCodecs,
} from "./codecs";

const caps = (
  result: Partial<MediaCapabilitiesDecodingInfo> | Error,
): MediaCapabilities =>
  ({
    decodingInfo: async (config: MediaDecodingConfiguration) => {
      expect(config).toMatchObject({
        type: "webrtc",
        video: { contentType: "video/AV1", width: 4096, height: 2304 },
      });
      if (result instanceof Error) throw result;
      return result as MediaCapabilitiesDecodingInfo;
    },
  }) as unknown as MediaCapabilities;

describe("av1Supported", () => {
  it("supported 与 powerEfficient 都为真才算支持", async () => {
    expect(
      await av1Supported(caps({ supported: true, powerEfficient: true })),
    ).toBe(true);
    expect(
      await av1Supported(caps({ supported: true, powerEfficient: false })),
    ).toBe(false);
    expect(
      await av1Supported(caps({ supported: false, powerEfficient: true })),
    ).toBe(false);
  });

  it("查询不到时按不支持处理", async () => {
    expect(await av1Supported(caps(new TypeError("webrtc")))).toBe(false);
    expect(await av1Supported({} as MediaCapabilities)).toBe(false);
    expect(await av1Supported(undefined)).toBe(false);
  });
});

describe("reportedCodecs", () => {
  it("自动且能硬件解码时上报 AV1", () => {
    expect(reportedCodecs("auto", true)).toEqual([VideoCodec.AV1]);
    expect(reportedCodecs("auto", false)).toEqual([]);
    expect(reportedCodecs("h264", true)).toEqual([]);
  });
});

const report = (entries: Record<string, unknown>[]) =>
  new Map(entries.map((e) => [e.id as string, e])) as unknown as RTCStatsReport;

describe("inboundVideoCodec", () => {
  it("取视频 inbound-rtp 对应的编码", () => {
    expect(
      inboundVideoCodec(
        report([
          { id: "a", type: "inbound-rtp", kind: "audio", codecId: "c1" },
          { id: "v", type: "inbound-rtp", kind: "video", codecId: "c2" },
          { id: "c1", type: "codec", mimeType: "audio/opus" },
          { id: "c2", type: "codec", mimeType: "video/AV1" },
        ]),
      ),
    ).toBe("video/AV1");
  });

  it("还没有视频时为 null", () => {
    expect(inboundVideoCodec(report([]))).toBeNull();
    expect(
      inboundVideoCodec(
        report([{ id: "v", type: "inbound-rtp", kind: "video" }]),
      ),
    ).toBeNull();
  });
});

describe("codecLabel", () => {
  it("显示名称", () => {
    expect(codecLabel("video/H264")).toBe("H.264");
    expect(codecLabel("video/AV1")).toBe("AV1");
  });
});
