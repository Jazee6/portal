import { create, fromBinary, toBinary } from "@bufbuild/protobuf";
import { ClipboardFrameSchema } from "@portal/proto/clipboard";
import { AccessLevel, Capability, ErrorCode } from "@portal/proto/common";
import { describe, expect, it } from "vitest";
import type { PortalClient } from "./client";
import {
  CLIP_CHUNK,
  ClipAssembler,
  clipFrames,
  DesktopClipboard,
  clipKeys,
  isPasteShortcut,
  isPNG,
  localAction,
  MAX_CLIP,
  pngSize,
} from "./clipboard";

const png = (n: number) => {
  const b = new Uint8Array(8 + n);
  b.set([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
  for (let i = 0; i < n; i++) b[8 + i] = i & 0xff;
  return b;
};

describe("clipFrames / ClipAssembler", () => {
  it("分块后拼回原内容", () => {
    const clip = { text: "剪贴板 ✓", png: png(CLIP_CHUNK * 2 + 5) };
    const frames = clipFrames(3, clip);
    expect(frames[0]).toMatchObject({ case: "begin", value: { id: 3 } });
    for (const f of frames.slice(1)) {
      expect(f?.case).toBe("data");
      if (f?.case === "data")
        expect(f.value.length).toBeLessThanOrEqual(CLIP_CHUNK);
    }
    const asm = new ClipAssembler();
    let got = null;
    for (const frame of frames) {
      got = asm.add(create(ClipboardFrameSchema, { frame })) ?? got;
    }
    expect(got?.clip.text).toBe(clip.text);
    expect(got?.clip.png).toEqual(clip.png);
    expect(got?.initial).toBe(false);
  });

  it("只有文本、空内容", () => {
    const asm = new ClipAssembler();
    const [begin, data] = clipFrames(1, { text: "hi", png: null });
    expect(asm.add(create(ClipboardFrameSchema, { frame: begin }))).toBeNull();
    expect(
      asm.add(create(ClipboardFrameSchema, { frame: data }))?.clip,
    ).toEqual({ text: "hi", png: null });
    const empty = clipFrames(2, { text: "", png: null });
    expect(empty).toHaveLength(1);
    expect(
      asm.add(create(ClipboardFrameSchema, { frame: empty[0] }))?.clip,
    ).toEqual({ text: "", png: null });
  });

  it("违反协议时抛出", () => {
    const asm = new ClipAssembler();
    expect(() =>
      asm.add(
        create(ClipboardFrameSchema, {
          frame: { case: "data", value: new Uint8Array(1) },
        }),
      ),
    ).toThrow();
    expect(() =>
      asm.add(
        create(ClipboardFrameSchema, {
          frame: { case: "begin", value: { pngSize: MAX_CLIP + 1 } },
        }),
      ),
    ).toThrow();
  });

  it("ack 不影响拼装", () => {
    const asm = new ClipAssembler();
    const [begin, data] = clipFrames(1, { text: "ab", png: null });
    asm.add(create(ClipboardFrameSchema, { frame: begin }));
    expect(
      asm.add(
        create(ClipboardFrameSchema, {
          frame: { case: "ack", value: { id: 9 } },
        }),
      ),
    ).toBeNull();
    expect(
      asm.add(create(ClipboardFrameSchema, { frame: data }))?.clip.text,
    ).toBe("ab");
  });
});

const keys = (strong: string, weak = strong) => ({ strong, weak });
const seen = (k: { strong: string; weak: string }, written = false) => ({
  keys: k,
  written,
});

describe("localAction", () => {
  const Y = keys("Y"),
    X = keys("X"),
    Z = keys("Z");

  it("有待写入的 Host 内容时：获得焦点先写入本地，粘贴不发送", () => {
    // Driver 不在时 Host 复制了 X，本地还是旧的 Y：不能用 Y 覆盖 X。
    const s = { pending: true, last: seen(Y), local: Y, remote: X };
    expect(localAction({ ...s, paste: false })).toBe("write");
    expect(localAction({ ...s, paste: true })).toBe("none");
    expect(localAction({ ...s, local: Z, paste: true })).toBe("none");
  });

  it("本地没变时不发送（Host 上复制了文件或富文本，再在 Host 上粘贴）", () => {
    for (const paste of [false, true]) {
      expect(
        localAction({
          pending: false,
          last: seen(Y),
          local: Y,
          remote: X,
          paste,
        }),
      ).toBe("none");
    }
  });

  it("本地变了才发送，Host 已经是这份内容时不发送", () => {
    for (const paste of [false, true]) {
      expect(
        localAction({
          pending: false,
          last: seen(Y),
          local: Z,
          remote: X,
          paste,
        }),
      ).toBe("send");
      expect(
        localAction({
          pending: false,
          last: seen(Y),
          local: X,
          remote: X,
          paste,
        }),
      ).toBe("none");
    }
  });

  it("还没看到过本地内容：获得焦点只记基准，粘贴则发送", () => {
    expect(
      localAction({
        pending: false,
        last: null,
        local: Y,
        remote: X,
        paste: false,
      }),
    ).toBe("none");
    expect(
      localAction({
        pending: false,
        last: null,
        local: Y,
        remote: X,
        paste: true,
      }),
    ).toBe("send");
    expect(
      localAction({
        pending: false,
        last: null,
        local: X,
        remote: X,
        paste: true,
      }),
    ).toBe("none");
  });

  it("自己写入的图片被浏览器重新编码后，按 weak 判断为没变", () => {
    const written = seen(keys("png-a", "img-16x16"), true);
    const reencoded = keys("png-a2", "img-16x16");
    expect(
      localAction({
        pending: false,
        last: written,
        local: reencoded,
        remote: null,
        paste: true,
      }),
    ).toBe("none");
    // 读到过的内容按 strong 判断：尺寸相同的另一张截图要发送。
    expect(
      localAction({
        pending: false,
        last: seen(reencoded),
        local: keys("png-b", "img-16x16"),
        remote: null,
        paste: true,
      }),
    ).toBe("send");
  });
});

const thumb = async () => "t";

describe("clipKeys", () => {
  it("区分文本与图片，统一换行", async () => {
    expect(await clipKeys({ text: "a\r\nb", png: null }, thumb)).toEqual(
      await clipKeys({ text: "a\nb", png: null }, thumb),
    );
    const a = await clipKeys({ text: "", png: png(4) }, thumb);
    const other = png(4);
    other[10] ^= 1;
    const b = await clipKeys({ text: "", png: other }, thumb);
    expect(a.strong).not.toBe(b.strong);
    // 尺寸与缩略图相同（重新编码）时 weak 相同。
    expect(a.weak).toBe(b.weak);
    expect((await clipKeys({ text: "a", png: png(4) }, thumb)).weak).not.toBe(
      a.weak,
    );
  });

  it("从 IHDR 读出尺寸", () => {
    const b = new Uint8Array(24);
    b.set(png(0));
    new DataView(b.buffer).setUint32(16, 2560);
    new DataView(b.buffer).setUint32(20, 1600);
    expect(pngSize(b)).toEqual({ w: 2560, h: 1600 });
    expect(pngSize(png(0))).toBeNull();
  });
});

const k = (
  code: string,
  mods: Partial<{ metaKey: boolean; ctrlKey: boolean; altKey: boolean }>,
) => ({
  code,
  metaKey: false,
  ctrlKey: false,
  altKey: false,
  ...mods,
});

describe("isPasteShortcut", () => {
  it("Mac 用 Cmd，其他系统用 Ctrl", () => {
    expect(isPasteShortcut(k("KeyV", { metaKey: true }), true)).toBe(true);
    expect(isPasteShortcut(k("KeyV", { ctrlKey: true }), true)).toBe(false);
    expect(isPasteShortcut(k("KeyV", { ctrlKey: true }), false)).toBe(true);
    expect(isPasteShortcut(k("KeyV", { metaKey: true }), false)).toBe(false);
    expect(
      isPasteShortcut(k("KeyV", { metaKey: true, altKey: true }), true),
    ).toBe(false);
    expect(isPasteShortcut(k("KeyC", { metaKey: true }), true)).toBe(false);
  });
});

describe("isPNG", () => {
  it("检查文件头", () => {
    expect(isPNG(png(0))).toBe(true);
    expect(isPNG(new TextEncoder().encode("GIF89a"))).toBe(false);
  });
});

class FakeChannel extends EventTarget {
  readyState: RTCDataChannelState = "open";
  bufferedAmount = 0;
  bufferedAmountLowThreshold = 0;
  sent: ReturnType<typeof fromBinary<typeof ClipboardFrameSchema>>[] = [];
  send(b: Uint8Array) {
    this.sent.push(fromBinary(ClipboardFrameSchema, b));
  }
  close() {
    this.readyState = "closed";
  }
  deliver(frame: FrameInit) {
    const b = toBinary(
      ClipboardFrameSchema,
      create(ClipboardFrameSchema, { frame }),
    );
    this.dispatchEvent(new MessageEvent("message", { data: b.slice().buffer }));
  }
}

type FrameInit = ReturnType<typeof clipFrames>[number];

function clipboardWith(dc: FakeChannel) {
  const client = {
    subscribe: () => () => {},
    getState: () => ({
      phase: "admitted",
      rtc: "connected",
      access: AccessLevel.FULL,
      capabilities: [Capability.DESKTOP],
    }),
    openChannel: () => dc,
  } as unknown as PortalClient;
  const c = new DesktopClipboard(client);
  // Host 先推一份空的初始内容，之后剪贴板才可用。
  dc.deliver({
    case: "begin",
    value: { id: 0, textSize: 0, pngSize: 0, initial: true },
  });
  return c;
}

const tick = () => new Promise((r) => setTimeout(r, 0));

describe("DesktopClipboard.send", () => {
  it("并发发送不交错：后一份的 begin 等前一份的帧发完", async () => {
    const dc = new FakeChannel();
    const c = clipboardWith(dc);
    await tick();
    // 每发一帧缓冲都满，要等 bufferedamountlow 才能发下一帧。
    const send = dc.send.bind(dc);
    dc.send = (b: Uint8Array) => {
      send(b);
      dc.bufferedAmount = 8 << 20;
    };
    const a = c.send({ text: "a".repeat(CLIP_CHUNK * 2), png: null });
    await tick();
    const b = c.send({ text: "b", png: null });
    for (let i = 0; i < 6; i++) {
      await tick();
      dc.bufferedAmount = 0;
      dc.dispatchEvent(new Event("bufferedamountlow"));
    }
    await tick();
    const ids = dc.sent.map((f) =>
      f.frame.case === "begin" ? `begin:${f.frame.value.id}` : f.frame.case,
    );
    expect(ids).toEqual(["begin:1", "data", "data", "begin:2", "data"]);
    for (const id of [1, 2])
      dc.deliver({ case: "ack", value: { id, error: ErrorCode.UNSPECIFIED } });
    expect(await a).toBe(true);
    expect(await b).toBe(true);
  });

  it("发送途中通道被本地关闭（不派发 close）时失败，不会一直等待", async () => {
    const dc = new FakeChannel();
    const c = clipboardWith(dc);
    await tick();
    const send = dc.send.bind(dc);
    dc.send = (b: Uint8Array) => {
      send(b);
      // pc.close() 关掉了通道：缓冲没有清空，也没有 close 事件。
      dc.readyState = "closed";
      dc.bufferedAmount = 8 << 20;
    };
    expect(await c.send({ text: "a".repeat(CLIP_CHUNK), png: null })).toBe(
      false,
    );
  });
});
