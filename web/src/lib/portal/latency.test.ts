import { describe, expect, it } from "vitest";
import { ClockSync, captureTime, LatencyMeter, percentiles } from "./latency";
import type { PortalClient } from "./client";

describe("percentiles", () => {
  it("与 Host 的算法一致", () => {
    const v = Array.from({ length: 100 }, (_, i) => 100 - i);
    expect(percentiles(v)).toEqual({ p50: 51, p95: 96, n: 100 });
    expect(percentiles([])).toBeNull();
  });
});

describe("ClockSync", () => {
  it("取往返最短的一次", () => {
    const c = new ClockSync();
    c.add(0, 100, 1_000_080); // 往返 100，偏差 1_000_030
    c.add(200, 210, 1_000_205); // 往返 10，偏差 1_000_000
    c.add(300, 340, 1_000_400);
    expect(c.best()).toEqual({ offset: 1_000_000, rtt: 10 });
  });
});

describe("captureTime", () => {
  it("按 90 kHz 换算，处理回绕", () => {
    const clock = { rtp: 0xffff_ff00, capturedMs: 1000 };
    expect(captureTime(0xffff_ff00 + 9000 - 2 ** 32, clock)).toBeCloseTo(1100);
    expect(captureTime(0xffff_ff00 - 900, clock)).toBeCloseTo(990);
    expect(captureTime(0x100, clock)).toBeCloseTo(1000 + 512 / 90);
  });
});

describe("LatencyMeter", () => {
  it("用时钟差与 RTP 映射算出采集到显示", async () => {
    const client = {
      onVideo: () => () => {},
      request: async () => ({
        result: {
          case: "videoTiming",
          value: {
            hostTimeUs: BigInt(
              Math.round(performance.now() * 1000) + 5_000_000_000,
            ),
            hasClock: true,
            rtpTimestamp: 1000,
            capturedUs: 5_000_000_000n,
            queue: { p50Us: 2000, p95Us: 4000, frames: 10 },
          },
        },
      }),
    } as unknown as PortalClient;
    const m = new LatencyMeter(client);
    m.start();
    await m.poll();
    // Host 时钟比本地快 5_000_000 ms；采集时刻（本地）≈ 0 + 10 ms。
    m.frame(1000 + 900, 40);
    const s = m.snapshot();
    expect(s.rtpTimestamp).toBe(true);
    expect(s.latency?.n).toBe(1);
    expect(Math.abs((s.latency?.p50 ?? 0) - 30)).toBeLessThan(5);
    expect(s.host?.queue).toEqual({ p50: 2, p95: 4, n: 10 });
    expect(s.host?.encode).toBeNull();
    // RTP 起点变了（换了视频轨）、映射还没更新：几小时的差值丢掉。
    m.frame(1000 + 2 ** 31, 40);
    expect(m.snapshot().latency?.n).toBe(1);
  });

  it("旧版 Host 返回错误时没有数据", async () => {
    const client = {
      onVideo: () => () => {},
      request: async () => ({ result: { case: "error", value: {} } }),
    } as unknown as PortalClient;
    const m = new LatencyMeter(client);
    m.start();
    await m.poll();
    m.frame(1, 1);
    expect(m.snapshot()).toMatchObject({ latency: null, host: null });
  });
});
