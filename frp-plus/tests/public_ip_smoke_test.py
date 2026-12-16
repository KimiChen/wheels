"""Offline tests for the read-only address fixture and WebSocket parser."""
import json
import unittest

from public_ip_smoke import MAX_FRAME, MAX_HEADER, ControlFrames, authenticate_upgrade, ws_frame
from smoke import SmokeFailure


TOKEN = "disposable-private-controller-token"


def upgrade(token=TOKEN, extra=""):
    return ("GET /agent/v1/ws HTTP/1.1\r\nHost: 127.0.0.1\r\n"
            f"Authorization: Bearer {token}\r\nUpgrade: websocket\r\nConnection: keep-alive,Upgrade\r\n"
            "Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" + extra + "\r\n").encode()


def client_frame(payload, opcode=1, final=True):
    raw = payload if isinstance(payload, bytes) else json.dumps(payload).encode()
    header = bytearray(ws_frame(raw, opcode))
    header[0] = (header[0] & 127) | (128 if final else 0)
    header[1] |= 128
    offset = 2 + (2 if header[1] & 127 == 126 else 8 if header[1] & 127 == 127 else 0)
    mask = b"mask"
    return bytes(header[:offset]) + mask + bytes(value ^ mask[index % 4] for index, value in enumerate(raw))


class AddressPeerTests(unittest.TestCase):
    def test_authentication_precedes_upgrade_and_capabilities(self):
        status, accept = authenticate_upgrade(upgrade(), TOKEN)
        self.assertEqual(status, 101)
        self.assertEqual(accept, "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=")
        for raw in (upgrade("wrong"), upgrade().replace(b"Authorization:", b"Absent:")):
            self.assertEqual(authenticate_upgrade(raw, TOKEN), (401, ""))
        for raw in (upgrade(extra="Authorization: Bearer " + TOKEN + "\r\n"),
                    upgrade().replace(b"/agent/v1/ws", b"/other"),
                    upgrade().replace(b"dGhlIHNhbXBsZSBub25jZQ==", b"bad-key"),
                    upgrade().replace(b"Version: 13", b"Version: 12"),
                    b"x" * (MAX_HEADER + 1), b"\xff\r\n\r\n"):
            self.assertEqual(authenticate_upgrade(raw, TOKEN), (400, ""))

    def test_fragmentation_utf8_and_interleaved_ping_are_lossless(self):
        observed, controls = [], []
        parser = ControlFrames(observed.append, lambda op, data: controls.append((op, data)))
        value = {"text": "配置\u0000" * 150}
        raw = json.dumps(value, ensure_ascii=False).encode()
        stream = client_frame(raw[:71], final=False) + client_frame(b"ping", 9) + client_frame(raw[71:], opcode=0)
        for offset in range(0, len(stream), 7):
            parser.feed(stream[offset:offset + 7])
        self.assertEqual(observed, [value])
        self.assertEqual(controls, [(9, b"ping")])
        self.assertEqual(parser.buffer, b"")
        self.assertIsNone(parser.fragment)

    def test_frames_messages_and_buffers_have_independent_bounds(self):
        value = {"value": "x" * 70000}
        observed = []
        parser = ControlFrames(observed.append, lambda *_: None)
        raw = client_frame(value)
        for offset in range(0, len(raw), 4096):
            parser.feed(raw[offset:offset + 4096])
        self.assertEqual(observed, [value])
        with self.assertRaisesRegex(SmokeFailure, "frame exceeded"):
            ControlFrames(lambda _: None, lambda *_: None).feed(b"\x81\xff" + (MAX_FRAME + 1).to_bytes(8, "big"))
        with self.assertRaisesRegex(SmokeFailure, "buffer exceeded"):
            ControlFrames(lambda _: None, lambda *_: None).feed(b"x" * (MAX_FRAME + 15))
        parser = ControlFrames(lambda _: None, lambda *_: None)
        parser.feed(client_frame(b"x" * (MAX_FRAME // 2), final=False))
        with self.assertRaisesRegex(SmokeFailure, "message exceeded"):
            parser.feed(client_frame(b"x" * (MAX_FRAME // 2 + 1), opcode=0))

    def test_invalid_payload_diagnostics_never_echo_private_data(self):
        frames = [b"\x81\x01x", client_frame(TOKEN.encode()), client_frame(TOKEN.encode(), opcode=0),
                  client_frame(b"x", opcode=9, final=False), client_frame(b"x", opcode=2)]
        for frame in frames:
            with self.subTest(size=len(frame)):
                with self.assertRaises(SmokeFailure) as caught:
                    ControlFrames(lambda _: None, lambda *_: None).feed(frame)
                self.assertNotIn(TOKEN, str(caught.exception))


if __name__ == "__main__":
    unittest.main()
