import { afterEach, describe, expect, it, vi } from "vitest";
import type { PortalClient } from "../client";
import type { TransformOptions } from "./messages";
import { WebCodecsReceiver } from "./receiver";

class FakeTransform {
  constructor(
    readonly worker: unknown,
    readonly options: TransformOptions,
  ) {}
}

class FakeWorker {
  listeners = new Map<string, (e: { message?: string }) => void>();
  addEventListener(type: string, l: (e: { message?: string }) => void) {
    this.listeners.set(type, l);
  }
}

let workers: FakeWorker[] = [];

const fakeReceiver = () =>
  ({
    transform: null as unknown,
    getParameters: () => ({
      codecs: [{ payloadType: 45, mimeType: "video/AV1" }],
    }),
  }) as unknown as RTCRtpReceiver;

function setup() {
  workers = [];
  vi.stubGlobal("RTCRtpScriptTransform", FakeTransform);
  vi.stubGlobal(
    "Worker",
    class extends FakeWorker {
      constructor() {
        super();
        workers.push(this);
      }
    },
  );
  let current: RTCRtpReceiver | null = fakeReceiver();
  let aux: RTCRtpReceiver | null = null;
  const videoListeners: (() => void)[] = [];
  const requests: string[] = [];
  const client = {
    onDispose: () => {},
    onVideo: (l: () => void) => {
      videoListeners.push(l);
      return () => {};
    },
    getVideoReceiver: () => current,
    getAuxReceiver: () => aux,
    request: async (r: { request: { case: string } }) => {
      requests.push(r.request.case);
      return { result: { case: "ack", value: {} } };
    },
  } as unknown as PortalClient;
  const reconnect = () => {
    current = fakeReceiver();
    for (const l of videoListeners) l();
    return current;
  };
  // 色度辅助轨到达（ontrack 晚于主视频轨）。
  const addAux = () => {
    aux = fakeReceiver();
    for (const l of videoListeners) l();
    return aux;
  };
  return { client, receiver: () => current!, reconnect, requests, addAux };
}

const transformOf = (r: RTCRtpReceiver) =>
  (r as unknown as { transform: FakeTransform | null }).transform;

afterEach(() => vi.unstubAllGlobals());

describe("WebCodecsReceiver", () => {
  it("attaches to a video receiver that already exists", () => {
    const { client, receiver } = setup();
    const rx = new WebCodecsReceiver(client);
    expect(rx.transformState()).toBe("none");
    rx.setEnabled(true);
    const t = transformOf(receiver());
    expect(t).toBeInstanceOf(FakeTransform);
    expect(t!.options.mode).toBe("decode");
    expect(t!.options.codecs).toEqual({ 45: "video/av1" });
    expect(rx.transformState()).toBe("decode");
    rx.setEnabled(false);
    expect(rx.transformState()).toBe("passthrough");
  });

  it("does not touch the receiver until enabled, and re-attaches after a reconnect", () => {
    const { client, receiver, reconnect } = setup();
    const rx = new WebCodecsReceiver(client);
    expect(transformOf(receiver())).toBeNull();
    rx.setEnabled(true);
    const next = reconnect();
    expect(transformOf(next)).toBeInstanceOf(FakeTransform);
    expect(workers).toHaveLength(1);
  });

  it("forwards keyframe requests to the Host", async () => {
    const { client, receiver, requests } = setup();
    const rx = new WebCodecsReceiver(client);
    rx.setEnabled(true);
    const port = transformOf(receiver())!.options.port;
    port.postMessage({ type: "keyframe" });
    await vi.waitFor(() => expect(requests).toContain("requestKeyframe"));
    port.close();
  });

  it("reports a worker that fails to load", () => {
    const { client } = setup();
    const rx = new WebCodecsReceiver(client);
    const failed = vi.fn();
    rx.onFailure(failed);
    rx.setEnabled(true);
    workers[0].listeners.get("error")!({ message: "404" });
    expect(failed).toHaveBeenCalledWith("worker: 404");
  });

  it("asks for a keyframe when packets arrive but no frame reaches the worker", async () => {
    vi.useFakeTimers();
    try {
      const { client, receiver, requests } = setup();
      let packets = 0;
      (receiver() as unknown as { getStats: unknown }).getStats = async () =>
        new Map([
          ["v", { type: "inbound-rtp", packetsReceived: (packets += 50) }],
        ]);
      const rx = new WebCodecsReceiver(client);
      rx.setEnabled(true);
      await vi.advanceTimersByTimeAsync(2500);
      expect(requests).toEqual([]);
      await vi.advanceTimersByTimeAsync(1000);
      expect(requests).toEqual(["requestKeyframe"]);
      rx.setEnabled(false);
      await vi.advanceTimersByTimeAsync(5000);
      expect(requests).toEqual(["requestKeyframe"]);
      transformOf(receiver())!.options.port.close();
    } finally {
      vi.useRealTimers();
    }
  });

  it("attaches the chroma aux receiver in aux mode, only once path B is on", async () => {
    const { client, receiver, addAux, requests } = setup();
    const rx = new WebCodecsReceiver(client);
    const a = addAux();
    expect(transformOf(a)).toBeNull();
    rx.setEnabled(true);
    const t = transformOf(a)!;
    expect(t.options.aux).toBe(true);
    expect(t.options.mode).toBe("decode");
    expect(transformOf(receiver())!.options.aux).toBe(false);
    // 辅助轨的帧带 aux 标记交给画面组件；它不请求关键帧。
    const got: boolean[] = [];
    rx.setFrameListener((_f, _rtp, isAux) => got.push(isAux));
    const port = t.options.port;
    port.postMessage({ type: "frame", frame: {}, rtp: 1 });
    await vi.waitFor(() => expect(got).toEqual([true]));
    port.postMessage({ type: "keyframe" });
    await new Promise((r) => setTimeout(r, 10));
    expect(requests).not.toContain("requestKeyframe");
    rx.setEnabled(false);
    expect(rx.transformState()).toBe("passthrough");
    port.close();
  });
});
