import { fromBinary } from "@bufbuild/protobuf";
import {
  InputEventSchema,
  MouseButton,
  PointerMoveSchema,
} from "@portal/proto/input";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { PortalClient } from "./client";
import {
  DesktopInput,
  hostKeyCode,
  RelativeAccumulator,
  mouseButton,
  videoPoint,
  videoToClient,
  wheelPixels,
} from "./input";

describe("videoPoint", () => {
  // 1000×500 的元素里显示 1600×1000 的画面：按高度缩放到 800×500，左右各 100 黑边。
  const rect = { left: 10, top: 20, width: 1000, height: 500 };

  it("扣掉左右黑边", () => {
    expect(videoPoint(rect, 1600, 1000, 110, 20)).toEqual({ x: 0, y: 0 });
    expect(videoPoint(rect, 1600, 1000, 510, 270)).toEqual({ x: 0.5, y: 0.5 });
    expect(videoPoint(rect, 1600, 1000, 910, 520)).toEqual({ x: 1, y: 1 });
  });

  it("黑边上返回 null，拖动时收到边缘", () => {
    expect(videoPoint(rect, 1600, 1000, 50, 100)).toBeNull();
    expect(videoPoint(rect, 1600, 1000, 50, 600, true)).toEqual({ x: 0, y: 1 });
  });

  it("扣掉上下黑边", () => {
    // 宽画面：1000×500 的元素里显示 2000×500，缩放到 1000×250，上下各 125 黑边。
    expect(videoPoint(rect, 2000, 500, 510, 20 + 125 + 125)).toEqual({
      x: 0.5,
      y: 0.5,
    });
    expect(videoPoint(rect, 2000, 500, 510, 30)).toBeNull();
  });

  it("还没有画面时返回 null", () => {
    expect(videoPoint(rect, 0, 0, 510, 270)).toBeNull();
  });

  it("videoToClient 是反向换算", () => {
    expect(videoToClient(rect, 1600, 1000, 0.5, 0.5)).toEqual({
      x: 510,
      y: 270,
    });
    expect(videoToClient(rect, 2000, 500, 1, 0)).toEqual({ x: 1010, y: 145 });
  });
});

describe("wheelPixels", () => {
  it("按 deltaMode 换算为像素", () => {
    expect(wheelPixels({ deltaX: 2, deltaY: -3, deltaMode: 0 })).toEqual({
      dx: 2,
      dy: -3,
    });
    expect(wheelPixels({ deltaX: 0, deltaY: 3, deltaMode: 1 })).toEqual({
      dx: 0,
      dy: 48,
    });
    expect(wheelPixels({ deltaX: 0, deltaY: 1, deltaMode: 2 })).toEqual({
      dx: 0,
      dy: 800,
    });
  });
});

describe("mouseButton", () => {
  it("映射 MouseEvent.button", () => {
    expect(mouseButton(0)).toBe(MouseButton.LEFT);
    expect(mouseButton(2)).toBe(MouseButton.RIGHT);
    expect(mouseButton(4)).toBe(MouseButton.FORWARD);
    expect(mouseButton(7)).toBeNull();
  });
});

describe("hostKeyCode", () => {
  it("Mac 操作 Windows / Linux 时 ⌘ 与 ⌃ 都发 Ctrl，⌥ 发 Alt", () => {
    expect(hostKeyCode("MetaLeft", true, "windows")).toBe("ControlLeft");
    expect(hostKeyCode("MetaRight", true, "linux")).toBe("ControlRight");
    expect(hostKeyCode("OSLeft", true, "windows")).toBe("ControlLeft");
    expect(hostKeyCode("ControlLeft", true, "windows")).toBe("ControlLeft");
    expect(hostKeyCode("AltLeft", true, "windows")).toBe("AltLeft");
    expect(hostKeyCode("KeyC", true, "windows")).toBe("KeyC");
  });
  it("Host 是 macOS、本机不是 Mac 或还不知道 Host 时不换", () => {
    expect(hostKeyCode("MetaLeft", true, "darwin")).toBe("MetaLeft");
    expect(hostKeyCode("MetaLeft", false, "windows")).toBe("MetaLeft");
    expect(hostKeyCode("MetaLeft", true, "")).toBe("MetaLeft");
  });
});

describe("RelativeAccumulator", () => {
  it("按浮点累加，发送时取整，不会逐条漂移", () => {
    const a = new RelativeAccumulator();
    for (let i = 0; i < 10; i++) a.add(0.4, -0.4);
    expect(a.value()).toEqual({ cumX: 4, cumY: -4 });
  });
  it("按 int32 回绕", () => {
    const a = new RelativeAccumulator();
    a.add(2 ** 31 + 5, 0);
    expect(a.value().cumX).toBe(-(2 ** 31) + 5);
  });
});

describe("粘滞修饰键", () => {
  it("实体 Shift 还按着时，粘滞 Shift 松开不会替它松开", () => {
    const { client, sent } = fakeClient();
    const input = new DesktopInput(client);
    input.key("ShiftLeft", true);
    input.key("ShiftLeft", true, false, undefined, "sticky:ShiftLeft");
    input.key("KeyA", true);
    input.key("KeyA", false);
    input.key("ShiftLeft", false, false, undefined, "sticky:ShiftLeft");
    expect(sent).toHaveLength(3);
    input.key("ShiftLeft", false);
    expect(sent).toHaveLength(4);
  });
});

function fakeClient() {
  const sent: { label: string; data: Uint8Array }[] = [];
  const channel = (label: string) => ({
    label,
    readyState: "open",
    send: (data: Uint8Array) => sent.push({ label, data }),
    close: () => {},
    addEventListener: () => {},
  });
  const client = {
    subscribe: () => () => {},
    getState: () => ({
      phase: "admitted",
      rtc: "connected",
      stalled: false,
      driver: { you: true, inputUnavailable: false },
    }),
    openChannel: channel,
  } as unknown as PortalClient;
  return { client, sent };
}

describe("DesktopInput 相对移动", () => {
  afterEach(() => vi.useRealTimers());

  it("发送累计值，停下后用新的 seq 补发两次；按键带上最近的 seq 与累计值", () => {
    vi.useFakeTimers();
    const { client, sent } = fakeClient();
    const input = new DesktopInput(client);
    input.moveBy(1.4, 2);
    input.moveBy(1.4, -1);
    const moves = () =>
      sent
        .filter((s) => s.label === "pointer")
        .map((s) => fromBinary(PointerMoveSchema, s.data));
    expect(
      moves().map((m) => [m.seq, m.rel?.seq, m.rel?.cumX, m.rel?.cumY]),
    ).toEqual([
      [1, 1, 1, 2],
      [2, 2, 3, 1],
    ]);
    vi.advanceTimersByTime(200);
    expect(moves().map((m) => [m.seq, m.rel?.cumX])).toEqual([
      [1, 1],
      [2, 3],
      [3, 3],
      [4, 3],
    ]);
    input.buttonHere(MouseButton.LEFT, true);
    const ev = fromBinary(
      InputEventSchema,
      sent.filter((s) => s.label === "input").at(-1)!.data,
    );
    expect(ev.event.case).toBe("button");
    if (ev.event.case === "button")
      expect(ev.event.value.rel).toMatchObject({ seq: 4, cumX: 3, cumY: 1 });
  });
});

const keys = (sent: { label: string; data: Uint8Array }[]) =>
  sent
    .filter((s) => s.label === "input")
    .map((s) => fromBinary(InputEventSchema, s.data).event)
    .flatMap((e) =>
      e.case === "key" ? [`${e.value.code}${e.value.down ? "↓" : "↑"}`] : [],
    );

describe("DesktopInput 按键", () => {
  it("⌘ 与 ⌃ 都发 ControlLeft：两个都松开才松开，先松 ⌃ 也会释放 ⌘ 期间按下的键", () => {
    const { client, sent } = fakeClient();
    const input = new DesktopInput(client);
    input.key("ControlLeft", true, false, false, "ControlLeft");
    input.key("ControlLeft", true, false, true, "MetaLeft");
    input.key("KeyC", true);
    input.key("ControlLeft", false, false, false, "ControlLeft");
    input.key("ControlLeft", false, false, true, "MetaLeft");
    expect(keys(sent)).toEqual([
      "ControlLeft↓",
      "KeyC↓",
      "ControlLeft↑",
      "KeyC↑",
    ]);
  });

  it("⌘ 的 keydown 丢了：松开 ⌘ 时仍释放其他键", () => {
    const { client, sent } = fakeClient();
    const input = new DesktopInput(client);
    input.key("KeyV", true);
    input.key("ControlLeft", false, false, true, "MetaLeft");
    expect(keys(sent)).toEqual(["KeyV↓", "KeyV↑"]);
  });
});

describe("输入边界", () => {
  it("NaN 坐标与位移被丢弃", () => {
    const rect = { left: 0, top: 0, width: 100, height: 100 };
    expect(videoPoint(rect, 100, 100, Number.NaN, 10)).toBeNull();
    const a = new RelativeAccumulator();
    a.add(Number.NaN, 1);
    a.add(2, 3);
    expect(a.value()).toEqual({ cumX: 2, cumY: 3 });
  });

  it("通道打开前缓存溢出：换成一条 releaseAll", () => {
    const { client, sent } = fakeClient();
    const channels: { readyState: string; listeners: (() => void)[] }[] = [];
    const c = client as unknown as {
      openChannel: (label: string) => unknown;
    };
    const open = c.openChannel;
    c.openChannel = (label: string) => {
      const ch = open(label) as {
        readyState: string;
        addEventListener: unknown;
      };
      const entry = {
        readyState: "connecting",
        listeners: [] as (() => void)[],
      };
      Object.defineProperty(ch, "readyState", { get: () => entry.readyState });
      ch.addEventListener = (_: string, l: () => void) =>
        entry.listeners.push(l);
      channels.push(entry);
      return ch;
    };
    const input = new DesktopInput(client);
    for (let i = 0; i < 300; i++) input.key(`Key${i}`, true);
    channels[0]!.readyState = "open";
    for (const l of channels[0]!.listeners) l();
    const events = sent
      .filter((s) => s.label === "input")
      .map((s) => fromBinary(InputEventSchema, s.data).event.case);
    expect(events).toEqual(["releaseAll"]);
  });
});
