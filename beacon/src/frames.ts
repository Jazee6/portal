import { create, toBinary } from "@bufbuild/protobuf";
import {
  type BeaconFrame,
  BeaconFrameSchema,
  DisconnectReason,
} from "@portal/proto/beacon";
import type { MessageInitShape } from "@bufbuild/protobuf";

export type BeaconFrameInit = MessageInitShape<
  typeof BeaconFrameSchema
>["frame"];

export function encodeBeaconFrame(
  frame: BeaconFrameInit,
): Uint8Array<ArrayBuffer> {
  const bytes = toBinary(
    BeaconFrameSchema,
    create(BeaconFrameSchema, { frame }) as BeaconFrame,
  );
  return bytes as Uint8Array<ArrayBuffer>;
}

/** 向 WebSocket 发送一帧；连接已关闭时忽略。 */
export function sendFrame(ws: WebSocket, frame: BeaconFrameInit): void {
  try {
    ws.send(encodeBeaconFrame(frame));
  } catch {
    // 连接正在关闭。
  }
}

/** 发送 Disconnected 后关闭连接。 */
export function disconnect(ws: WebSocket, reason: DisconnectReason): void {
  sendFrame(ws, { case: "disconnected", value: { reason } });
  try {
    ws.close(1000, DisconnectReason[reason]);
  } catch {
    // 已关闭。
  }
}

/**
 * 接受 WebSocket 后立即发送 Disconnected 并关闭。
 * 浏览器读不到升级失败时的 HTTP 状态码，所以 Controller 的拒绝都走这条路。
 */
export function rejectWebSocket(reason: DisconnectReason): Response {
  const { 0: client, 1: server } = new WebSocketPair();
  server.accept();
  disconnect(server, reason);
  return new Response(null, { status: 101, webSocket: client });
}
