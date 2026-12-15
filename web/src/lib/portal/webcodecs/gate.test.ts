import { describe, expect, it } from "vitest";
import {
  AV1_CODEC,
  DecodeGate,
  HEVC_CODEC,
  decoderCodec,
  h264Codec,
  RtpClock,
} from "./gate";

const h264 = (
  type: "key" | "delta",
  frameId?: number,
  dependencies?: number[],
) => ({
  payloadType: 106,
  mime: "video/h264",
  type,
  frameId,
  dependencies,
});

describe("DecodeGate", () => {
  it("drops delta frames until the first key frame and asks for one", () => {
    const g = new DecodeGate(500);
    expect(g.next(h264("delta"), 0)).toEqual({
      action: { kind: "drop" },
      askKeyframe: true,
    });
    // 节流：间隔内不重复请求。
    expect(g.next(h264("delta"), 100).askKeyframe).toBe(false);
    expect(g.next(h264("delta"), 600).askKeyframe).toBe(true);
    expect(g.next(h264("key"), 700)).toEqual({
      action: { kind: "decode", configure: true },
      askKeyframe: false,
    });
    expect(g.next(h264("delta"), 710).action).toEqual({
      kind: "decode",
      configure: false,
    });
  });

  it("waits for a key frame and reconfigures when the payload type changes", () => {
    const g = new DecodeGate(500);
    g.next(h264("key"), 0);
    const av1 = { payloadType: 45, mime: "video/av1", type: "delta" as const };
    expect(g.next(av1, 10)).toEqual({
      action: { kind: "drop" },
      askKeyframe: true,
    });
    expect(g.next({ ...av1, type: "key" }, 20).action).toEqual({
      kind: "decode",
      configure: true,
    });
  });

  it("asks for a key frame when a reference frame is missing", () => {
    const g = new DecodeGate(500);
    g.next(h264("key", 10), 0);
    expect(g.next(h264("delta", 11, [10]), 1).action.kind).toBe("decode");
    const lost = g.next(h264("delta", 13, [12]), 2);
    expect(lost).toEqual({ action: { kind: "drop" }, askKeyframe: true });
    // 之后的帧也丢，直到关键帧。
    expect(g.next(h264("delta", 14, [13]), 3).action.kind).toBe("drop");
    expect(g.next(h264("key", 20), 4).action).toEqual({
      kind: "decode",
      configure: false,
    });
  });

  it("reconfigures after a decoder error", () => {
    const g = new DecodeGate(500);
    g.next(h264("key"), 0);
    g.failed();
    expect(g.next(h264("delta"), 1).action.kind).toBe("drop");
    expect(g.next(h264("key"), 2).action).toEqual({
      kind: "decode",
      configure: true,
    });
  });

  it("ignores empty frames and unknown codecs without asking", () => {
    const g = new DecodeGate(500);
    expect(
      g.next({ payloadType: 106, mime: "video/h264", type: "empty" }, 0)
        .askKeyframe,
    ).toBe(false);
    expect(
      g.next({ payloadType: 99, mime: null, type: "delta" }, 0).askKeyframe,
    ).toBe(false);
  });
});

describe("h264Codec", () => {
  it("reads profile, constraints and level from the SPS", () => {
    // AUD，然后 SPS：Constrained Baseline（42 e0），level 5.1（0x33），4 字节起始码。
    const data = new Uint8Array([
      0, 0, 0, 1, 0x09, 0xf0, 0, 0, 0, 1, 0x67, 0x42, 0xe0, 0x33, 0xab, 0, 0, 1,
      0x68, 0xce,
    ]);
    expect(h264Codec(data)).toBe("avc1.42e033");
  });

  it("returns null without an SPS", () => {
    expect(h264Codec(new Uint8Array([0, 0, 1, 0x65, 0x88, 0x84]))).toBeNull();
    // forbidden_zero_bit 为 1：不是合法的 SPS。
    expect(
      h264Codec(new Uint8Array([0, 0, 1, 0xe7, 0x42, 0xe0, 0x33])),
    ).toBeNull();
  });

  it("maps MIME types to codec strings", () => {
    expect(decoderCodec("video/av1", new Uint8Array())).toBe(AV1_CODEC);
    expect(decoderCodec("video/h265", new Uint8Array())).toBe(HEVC_CODEC);
    expect(decoderCodec("video/vp8", new Uint8Array())).toBeNull();
  });
});

describe("RtpClock", () => {
  it("unwraps 32-bit timestamps monotonically", () => {
    const c = new RtpClock();
    expect(c.unwrap(0xffff_ff00)).toBe(0);
    expect(c.unwrap(0x100)).toBe(0x200);
    expect(c.unwrap(0x200)).toBe(0x300);
    expect(c.micros(0x200 + 90_000)).toBe(
      Math.round(((0x300 + 90_000) * 100) / 9),
    );
  });
});
