import { VideoCodec } from "@portal/proto/control";
import { describe, expect, it } from "vitest";
import {
  av1Supported,
  codecLabel,
  hevcHdrSupported,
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
  it("自动且能硬件解码时上报 AV1 与 HEVC Main10", () => {
    expect(reportedCodecs("auto", true, false)).toEqual([VideoCodec.AV1]);
    expect(reportedCodecs("auto", false, false)).toEqual([]);
    expect(reportedCodecs("auto", true, true)).toEqual([
      VideoCodec.AV1,
      VideoCodec.H265_MAIN10,
    ]);
    expect(reportedCodecs("auto", false, true)).toEqual([
      VideoCodec.H265_MAIN10,
    ]);
    expect(reportedCodecs("h264", true, true)).toEqual([]);
  });
});

const hevcCaps = (
  answer: (
    c: MediaDecodingConfiguration,
  ) => Partial<MediaCapabilitiesDecodingInfo>,
) =>
  ({
    decodingInfo: async (c: MediaDecodingConfiguration) =>
      answer(c) as MediaCapabilitiesDecodingInfo,
  }) as unknown as MediaCapabilities;
describe("hevcHdrSupported", () => {
  const yes = { supported: true, powerEfficient: true };
  it("WebRTC 能收 H265，且能硬件解码 Main10 PQ 才算", async () => {
    const seen: MediaDecodingConfiguration[] = [];
    expect(await hevcHdrSupported(hevcCaps((c) => (seen.push(c), yes)))).toBe(
      true,
    );
    expect(seen).toContainEqual(
      expect.objectContaining({
        type: "webrtc",
        video: expect.objectContaining({ contentType: "video/H265" }),
      }),
    );
    expect(seen).toContainEqual(
      expect.objectContaining({
        type: "media-source",
        video: expect.objectContaining({
          transferFunction: "pq",
          colorGamut: "rec2020",
        }),
      }),
    );
    // 只能软件解码 Main10 PQ（或不支持）时不算。
    expect(
      await hevcHdrSupported(
        hevcCaps((c) =>
          c.type === "media-source"
            ? { supported: true, powerEfficient: false }
            : yes,
        ),
      ),
    ).toBe(false);
    expect(
      await hevcHdrSupported(
        hevcCaps((c) => (c.type === "webrtc" ? { supported: false } : yes)),
      ),
    ).toBe(false);
  });
  it("查询报错（如 Firefox 不认识的配置）时按不支持处理", async () => {
    const bad = {
      decodingInfo: async () => {
        throw new TypeError("invalid");
      },
    } as unknown as MediaCapabilities;
    expect(await hevcHdrSupported(bad)).toBe(false);
    expect(await hevcHdrSupported(undefined)).toBe(false);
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

  it("Firefox 没有 trackIdentifier：按主视频段的 mid 排除排在后面的辅助轨", () => {
    const stats = report([
      { id: "v", type: "inbound-rtp", kind: "video", mid: "0", codecId: "c1" },
      { id: "x", type: "inbound-rtp", kind: "video", mid: "2", codecId: "c2" },
      { id: "c1", type: "codec", mimeType: "video/AV1" },
      { id: "c2", type: "codec", mimeType: "video/H264" },
    ]);
    expect(inboundVideoCodec(stats, "aux-track", "0")).toBe("video/AV1");
    expect(inboundVideoCodec(stats, "aux-track")).toBe("video/AV1");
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
    expect(codecLabel("video/H265")).toBe("HEVC");
  });
});
