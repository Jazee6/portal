import { VideoCodec } from "@portal/proto/control";
import { describe, expect, it } from "vitest";
import {
  av1Supported,
  codecLabel,
  hevcHdrSupported,
  hevcSupported,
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

const hevcCaps = (
  answer: (
    c: MediaDecodingConfiguration,
  ) => Partial<MediaCapabilitiesDecodingInfo>,
) =>
  ({
    decodingInfo: async (c: MediaDecodingConfiguration) =>
      answer(c) as MediaCapabilitiesDecodingInfo,
  }) as unknown as MediaCapabilities;
describe("reportedCodecs", () => {
  const all = { av1: true, hevc: true, hevcHdr: true };
  it("上报能硬件解码的编码，自动时不带偏好", () => {
    expect(
      reportedCodecs("auto", { av1: true, hevc: false, hevcHdr: false }),
    ).toEqual({ codecs: [VideoCodec.AV1], preferred: VideoCodec.UNSPECIFIED });
    expect(
      reportedCodecs("auto", { av1: false, hevc: false, hevcHdr: false })
        .codecs,
    ).toEqual([]);
    expect(reportedCodecs("auto", all).codecs).toEqual([
      VideoCodec.AV1,
      VideoCodec.H265_MAIN,
      VideoCodec.H265_MAIN10,
    ]);
    expect(
      reportedCodecs("auto", { av1: false, hevc: false, hevcHdr: true }).codecs,
    ).toEqual([VideoCodec.H265_MAIN10]);
  });
  it("“X 优先”只带偏好，不排除其他编码", () => {
    expect(reportedCodecs("av1", all)).toEqual({
      codecs: [VideoCodec.AV1, VideoCodec.H265_MAIN, VideoCodec.H265_MAIN10],
      preferred: VideoCodec.AV1,
    });
    expect(
      reportedCodecs("hevc", { av1: true, hevc: false, hevcHdr: false }),
    ).toEqual({ codecs: [VideoCodec.AV1], preferred: VideoCodec.H265_MAIN });
  });
  it("仅 H.264 什么都不上报（也就没有 HDR）", () => {
    expect(reportedCodecs("h264", all)).toEqual({
      codecs: [],
      preferred: VideoCodec.UNSPECIFIED,
    });
  });
});

describe("hevcSupported", () => {
  const yes = { supported: true, powerEfficient: true };
  it("WebRTC 能收 H265，且能硬件解码 Main 才算，不要求 PQ", async () => {
    const seen: MediaDecodingConfiguration[] = [];
    expect(await hevcSupported(hevcCaps((c) => (seen.push(c), yes)))).toBe(
      true,
    );
    expect(seen).toContainEqual(
      expect.objectContaining({
        type: "webrtc",
        video: expect.objectContaining({ contentType: "video/H265" }),
      }),
    );
    const ms = seen.find((c) => c.type === "media-source");
    expect(ms?.video?.contentType).toContain("hvc1.1.6");
    expect(ms?.video?.transferFunction).toBeUndefined();
    expect(
      await hevcSupported(
        hevcCaps((c) =>
          c.type === "media-source"
            ? { supported: true, powerEfficient: false }
            : yes,
        ),
      ),
    ).toBe(false);
    expect(await hevcSupported(undefined)).toBe(false);
  });
});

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
