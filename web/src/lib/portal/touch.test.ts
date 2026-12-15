import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  charToKey,
  clampView,
  contentBox,
  DOUBLE_TAP,
  followView,
  type GestureSink,
  IDENTITY,
  LONG_PRESS,
  StickyMods,
  TouchGestures,
  zoomView,
} from "./touch";

function setup(mode: "trackpad" | "direct" = "trackpad", input = true) {
  const log: string[] = [];
  const sink: GestureSink = {
    moveBy: (dx, dy) => log.push(`by ${Math.sign(dx)},${Math.sign(dy)}`),
    moveTo: (x, y, clamp) => {
      // x < 0 视为黑边。
      if (x < 0 && !clamp) return false;
      log.push(`to ${Math.max(0, x)},${y}`);
      return true;
    },
    button: (b, down) => log.push(`${b} ${down ? "down" : "up"}`),
    scroll: (dx, dy) => log.push(`scroll ${dx},${dy}`),
    zoom: (f, _x, _y, dx, dy) =>
      log.push(`zoom ${f > 1 ? "in" : f < 1 ? "out" : "1"} ${dx},${dy}`),
  };
  const g = new TouchGestures(sink);
  g.mode = mode;
  g.input = input;
  return { g, log };
}

beforeEach(() => vi.useFakeTimers());
afterEach(() => vi.useRealTimers());

describe("TouchGestures 触控板模式", () => {
  it("轻点等待双击窗口后单击", () => {
    const { g, log } = setup();
    g.down(1, 10, 10, 0);
    g.up(1, 50);
    expect(log).toEqual([]);
    vi.advanceTimersByTime(DOUBLE_TAP);
    expect(log).toEqual(["left down", "left up"]);
  });

  it("小于阈值的抖动仍是轻点；滑动移动指针，不点击", () => {
    const { g, log } = setup();
    g.down(1, 10, 10, 0);
    g.move(1, 13, 12, 10);
    g.up(1, 50);
    vi.advanceTimersByTime(DOUBLE_TAP);
    expect(log).toEqual(["left down", "left up"]);
    log.length = 0;
    g.down(1, 10, 10, 1000);
    g.move(1, 30, 5, 1016);
    g.up(1, 1100);
    vi.advanceTimersByTime(LONG_PRESS);
    expect(log).toEqual(["by 1,-1"]);
  });

  it("连续轻点两次为双击", () => {
    const { g, log } = setup();
    g.down(1, 10, 10, 0);
    g.up(1, 50);
    g.down(1, 10, 10, 150);
    g.up(1, 200);
    vi.advanceTimersByTime(DOUBLE_TAP);
    expect(log).toEqual(["left down", "left up", "left down", "left up"]);
  });

  it("轻点后按住移动为拖动，只按下一次", () => {
    const { g, log } = setup();
    g.down(1, 10, 10, 0);
    g.up(1, 50);
    g.down(1, 10, 10, 150);
    g.move(1, 40, 10, 170);
    g.up(1, 300);
    vi.advanceTimersByTime(LONG_PRESS);
    expect(log).toEqual(["left down", "by 1,0", "left up"]);
  });

  it("长按右键，之后移动和松开都不再触发", () => {
    const { g, log } = setup();
    g.down(1, 10, 10, 0);
    vi.advanceTimersByTime(LONG_PRESS);
    g.move(1, 60, 60, 700);
    g.up(1, 800);
    vi.advanceTimersByTime(DOUBLE_TAP);
    expect(log).toEqual(["right down", "right up"]);
  });

  it("双指轻点右键；双指平移为滚动，方向与手指相反", () => {
    const { g, log } = setup();
    g.down(1, 10, 10, 0);
    g.down(2, 60, 10, 10);
    g.up(1, 100);
    g.up(2, 110);
    expect(log).toEqual(["right down", "right up"]);
    log.length = 0;
    g.down(1, 10, 100, 1000);
    g.down(2, 60, 100, 1000);
    g.move(1, 10, 80, 1010);
    g.move(2, 60, 80, 1010);
    g.up(1, 1100);
    g.up(2, 1100);
    expect(log).toEqual(["scroll 0,10", "scroll 0,10"]);
  });

  it("双指距离变化为缩放并锁定，不再滚动", () => {
    const { g, log } = setup();
    g.down(1, 100, 100, 0);
    g.down(2, 200, 100, 0);
    g.move(2, 240, 100, 10);
    g.move(1, 100, 80, 20);
    expect(log).toEqual(["zoom in 20,0", "zoom in 0,-10"]);
  });

  it("只动一根手指的捏合也是缩放", () => {
    const { g, log } = setup();
    g.down(1, 100, 100, 0);
    g.down(2, 200, 100, 0);
    g.move(2, 210, 100, 10);
    g.move(2, 220, 100, 20);
    expect(log).toEqual(["zoom in 5,0", "zoom in 5,0"]);
  });

  it("第三根手指放弃手势；reset 松开拖动", () => {
    const { g, log } = setup();
    g.down(1, 0, 0, 0);
    g.down(2, 50, 0, 0);
    g.down(3, 90, 0, 0);
    g.up(1, 50);
    g.up(2, 50);
    g.up(3, 50);
    expect(log).toEqual([]);
    g.down(1, 10, 10, 1000);
    g.up(1, 1050);
    g.down(1, 10, 10, 1100);
    g.move(1, 50, 10, 1120);
    g.reset();
    expect(log).toEqual(["left down", "by 1,0", "left up"]);
  });
});

describe("TouchGestures 直接点击模式", () => {
  it("轻点立即在手指处单击；按住移动为拖动", () => {
    const { g, log } = setup("direct");
    g.down(1, 10, 20, 0);
    g.up(1, 50);
    expect(log).toEqual(["to 10,20", "left down", "left up"]);
    log.length = 0;
    g.down(1, 10, 20, 100);
    g.move(1, 30, 20, 120);
    g.up(1, 200);
    expect(log).toEqual(["to 10,20", "left down", "to 30,20", "left up"]);
  });
});

describe("TouchGestures 直接点击模式（黑边）", () => {
  it("按在黑边上不点击、不拖动、不长按；拖到黑边收到边缘", () => {
    const { g, log } = setup("direct");
    g.down(1, -5, 20, 0);
    g.move(1, 30, 20, 20);
    vi.advanceTimersByTime(LONG_PRESS);
    g.up(1, 600);
    expect(log).toEqual([]);
    g.down(1, 10, 20, 1000);
    g.move(1, -30, 20, 1020);
    g.up(1, 1100);
    expect(log).toEqual(["to 10,20", "left down", "to 0,20", "left up"]);
  });
});

describe("TouchGestures 只能观看", () => {
  it("单指平移视图，轻点和长按无效", () => {
    const { g, log } = setup("trackpad", false);
    g.down(1, 10, 10, 0);
    vi.advanceTimersByTime(LONG_PRESS);
    g.up(1, 600);
    vi.advanceTimersByTime(DOUBLE_TAP);
    expect(log).toEqual([]);
    g.down(1, 10, 10, 1000);
    g.move(1, 30, 10, 1010);
    expect(log).toEqual(["zoom 1 20,0"]);
  });
});

describe("视图", () => {
  const full = contentBox(100, 100, 100, 100);

  it("缩放限制在 1–4 倍，画面盖住容器", () => {
    expect(clampView({ s: 0.5, x: 10, y: 10 }, full)).toEqual(IDENTITY);
    expect(clampView({ s: 8, x: -1000, y: 5 }, full)).toEqual({
      s: 4,
      x: -300,
      y: 0,
    });
  });

  it("有黑边时按画面限制：比容器小的方向居中，大的方向不露黑边", () => {
    // 竖屏手机上的横向画面：100×200 的容器，画面 100×50，上下各 75 黑边。
    const b = contentBox(100, 200, 200, 100);
    expect(b).toMatchObject({ cy: 75, ch: 50 });
    // 2 倍：画面 200×100，高度仍小于容器，垂直居中；水平方向限制在 [-100, 0]。
    expect(clampView({ s: 2, x: -500, y: 0 }, b)).toEqual({
      s: 2,
      x: -100,
      y: 50 - 150,
    });
    // 4 倍：画面高 200，正好铺满。
    expect(clampView({ s: 4, x: 0, y: 0 }, b).y).toBe(-300);
  });

  it("以中心点缩放，中心点下的内容不动", () => {
    const v = zoomView(IDENTITY, 2, 50, 50, 0, 0, full);
    expect(v).toEqual({ s: 2, x: -50, y: -50 });
    expect(v.x + v.s * 50).toBe(50);
  });

  it("指针靠近边缘时跟随平移", () => {
    const v = { s: 2, x: -50, y: -50 };
    expect(followView(v, 50, 50, full, 10)).toEqual(v);
    expect(followView(v, 95, 50, full, 10)).toEqual({ s: 2, x: -55, y: -50 });
    expect(followView(v, -100, 50, full, 10)).toEqual({ s: 2, x: 0, y: -50 });
  });
});

describe("StickyMods", () => {
  it("clearMod 不论一次还是锁定都关掉", () => {
    const m = new StickyMods();
    m.tap("meta");
    m.clearMod("meta");
    expect(m.getSnapshot().meta).toBe("off");
    m.tap("meta");
    m.tap("meta");
    m.clearMod("meta");
    expect(m.getSnapshot().meta).toBe("off");
  });

  it("点一下用一次，点两下锁定，第三下关闭", () => {
    const m = new StickyMods();
    m.tap("ctrl");
    m.tap("shift");
    m.tap("shift");
    expect(m.codes()).toEqual(["ControlLeft", "ShiftLeft"]);
    m.consume();
    expect(m.codes()).toEqual(["ShiftLeft"]);
    m.tap("shift");
    expect(m.codes()).toEqual([]);
  });
});

describe("charToKey", () => {
  it("换算为美式键盘的物理键", () => {
    expect(charToKey("c")).toEqual({ code: "KeyC", shift: false });
    expect(charToKey("C")).toEqual({ code: "KeyC", shift: true });
    expect(charToKey("7")).toEqual({ code: "Digit7", shift: false });
    expect(charToKey("@")).toEqual({ code: "Digit2", shift: true });
    expect(charToKey("?")).toEqual({ code: "Slash", shift: true });
    expect(charToKey("\\")).toEqual({ code: "Backslash", shift: false });
    expect(charToKey("中")).toBeNull();
  });
});
