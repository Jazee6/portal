import { describe, expect, it } from "vitest";
import { summarizeStats } from "./debug";

function report(entries: Record<string, unknown>[]): RTCStatsReport {
  return new Map(
    entries.map((e) => [e.id as string, e]),
  ) as unknown as RTCStatsReport;
}

const base = [
  { id: "T", type: "transport", selectedCandidatePairId: "P" },
  {
    id: "P",
    type: "candidate-pair",
    localCandidateId: "L",
    remoteCandidateId: "R",
    currentRoundTripTime: 0.012,
    availableOutgoingBitrate: 3_000_000,
  },
  {
    id: "L",
    type: "local-candidate",
    candidateType: "host",
    protocol: "udp",
    address: "192.168.1.2",
  },
  {
    id: "R",
    type: "remote-candidate",
    candidateType: "relay",
    protocol: "udp",
  },
  { id: "C45", type: "codec", mimeType: "video/AV1", payloadType: 45 },
];

function inbound(t: number, extra: Record<string, unknown>) {
  return {
    id: "IV",
    type: "inbound-rtp",
    kind: "video",
    codecId: "C45",
    timestamp: t,
    ...extra,
  };
}

describe("summarizeStats", () => {
  it("summarizes the selected pair without addresses", () => {
    const s = summarizeStats(report(base));
    expect(s.network).toEqual({
      local: { type: "host", protocol: "udp", relayProtocol: undefined },
      remote: { type: "relay", protocol: "udp", relayProtocol: undefined },
      rttMs: 12,
      bytesReceived: undefined,
    });
    expect(JSON.stringify(s)).not.toContain("192.168");
    expect(s.video).toBeNull();
  });

  it("computes rates from two samples", () => {
    const prev = report([
      ...base,
      inbound(1000, {
        bytesReceived: 1000,
        framesDecoded: 10,
        // 之前的抖动缓冲与解码都很慢：只看这个间隔里的平均。
        jitterBufferDelay: 10,
        jitterBufferEmittedCount: 20,
        totalDecodeTime: 1,
      }),
    ]);
    const cur = report([
      ...base,
      inbound(3000, {
        bytesReceived: 501_000,
        framesDecoded: 130,
        frameWidth: 1920,
        frameHeight: 1080,
        jitter: 0.004,
        jitterBufferDelay: 12,
        jitterBufferEmittedCount: 120,
        totalDecodeTime: 1.36,
      }),
    ]);
    const v = summarizeStats(cur, prev).video!;
    expect(v.mimeType).toBe("video/AV1");
    expect(v.payloadType).toBe(45);
    expect(v.bitrate).toBe(2_000_000);
    expect(v.fps).toBe(60);
    expect(v.jitterMs).toBe(4);
    expect(v.jitterBufferDelayMs).toBe(20);
    expect(v.decodeTimeMs).toBeCloseTo(3);
  });

  it("leaves rates empty without a usable previous sample", () => {
    const cur = report([
      ...base,
      inbound(3000, { bytesReceived: 10, framesDecoded: 1 }),
    ]);
    const prev = report([
      ...base,
      inbound(1000, { bytesReceived: 50, framesDecoded: 5 }),
    ]);
    expect(summarizeStats(cur).video!.bitrate).toBeUndefined();
    expect(summarizeStats(cur, prev).video!.bitrate).toBeUndefined();
    expect(summarizeStats(cur, prev).video!.decodeTimeMs).toBeUndefined();
  });

  it("falls back to the nominated pair", () => {
    const s = summarizeStats(
      report([
        {
          id: "P",
          type: "candidate-pair",
          nominated: true,
          state: "succeeded",
          localCandidateId: "L",
          remoteCandidateId: "R",
        },
        { id: "L", type: "local-candidate", candidateType: "srflx" },
      ]),
    );
    expect(s.network?.local?.type).toBe("srflx");
    expect(s.network?.remote).toBeUndefined();
  });
});
