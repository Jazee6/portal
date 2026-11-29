import { create, fromBinary, toBinary } from "@bufbuild/protobuf";
import { EnvelopeKind, EnvelopeSchema } from "@portal/proto/beacon";
import { expect, test } from "vitest";

test("Envelope 编码往返", () => {
  const envelope = create(EnvelopeSchema, {
    from: "host",
    to: "c1",
    kind: EnvelopeKind.SIGNAL,
    payload: new Uint8Array([1, 2, 3]),
  });
  const decoded = fromBinary(
    EnvelopeSchema,
    toBinary(EnvelopeSchema, envelope),
  );
  expect(decoded.to).toBe("c1");
  expect(decoded.kind).toBe(EnvelopeKind.SIGNAL);
  expect(decoded.payload).toEqual(new Uint8Array([1, 2, 3]));
});
