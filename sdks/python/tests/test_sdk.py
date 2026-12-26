"""Offline tests for the NeoDesk CDAP Python SDK."""

from __future__ import annotations

import asyncio
import json
import sys
import unittest
from datetime import datetime
from pathlib import Path

import websockets

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from neodesk_cdap import CDAPBridge, gauge, toggle  # noqa: E402
from neodesk_cdap.protocol import (  # noqa: E402
    Message,
    auth_payload_api_key,
    auth_payload_device_token,
    auth_payload_user_password,
)


class ProtocolTests(unittest.TestCase):
    def test_message_round_trip(self) -> None:
        original = Message(type="telemetry", payload={"temperature": 21}, id="message-1")
        encoded = original.to_json()
        decoded = Message.from_json(encoded)

        self.assertEqual(decoded.type, "telemetry")
        self.assertEqual(decoded.payload, {"temperature": 21})
        self.assertEqual(decoded.id, "message-1")
        self.assertIsNotNone(decoded.timestamp)
        self.assertEqual(json.loads(encoded)["type"], "telemetry")

    def test_times_are_rfc3339_utc_with_milliseconds(self) -> None:
        stamp = json.loads(Message(type="telemetry").to_json())["timestamp"]
        self.assertRegex(stamp, r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$")

    def test_auth_payloads(self) -> None:
        self.assertEqual(
            auth_payload_api_key("key", "device", "2.0.0"),
            {
                "method": "api_key",
                "key": "key",
                "device_id": "device",
                "client_version": "2.0.0",
            },
        )
        self.assertEqual(auth_payload_device_token("token")["method"], "device_token")
        self.assertEqual(auth_payload_user_password("admin", "password")["method"], "user_password")


def offline_bridge(**kwargs) -> tuple[CDAPBridge, list[dict]]:
    """A bridge whose messages go into the returned list instead of a socket."""
    bridge = CDAPBridge("ws://127.0.0.1:1/cdap", device_id="device-1", **kwargs)
    sent: list[dict] = []

    async def fake_send(message_type: str, payload: dict) -> None:
        sent.append({"type": message_type, "payload": payload})

    bridge._send = fake_send  # type: ignore[method-assign]
    return bridge, sent


class BridgeTests(unittest.TestCase):
    def test_widget_defaults_and_manifest(self) -> None:
        bridge = CDAPBridge(
            "ws://127.0.0.1:1/cdap",
            device_id="device-1",
            device_name="Test bridge",
            heartbeat_seconds=1,
            bridge_name="test",
            bridge_version="2.1.0",
        )
        bridge.add_widget(gauge("temperature", "Temperature", max_val=50))
        bridge.add_widget(toggle("heater", "Heater"))
        bridge.add_alert("hot", "temperature > 40", label="Too hot", severity="critical", message="{temperature} °C")
        with self.assertRaises(ValueError):
            bridge.add_alert("loud", "temperature > 40", severity="loud")

        manifest = bridge._build_manifest()
        self.assertEqual(manifest["manifest_version"], "1.0")
        self.assertEqual(manifest["device"]["name"], "Test bridge")
        self.assertEqual(manifest["device"]["type"], "iot")
        self.assertEqual([widget["id"] for widget in manifest["widgets"]], ["temperature", "heater"])
        self.assertEqual(
            manifest["alerts"],
            [{"id": "hot", "label": "Too hot", "severity": "critical", "condition": "temperature > 40", "message": "{temperature} °C"}],
        )
        self.assertEqual(manifest["bridge"]["version"], "2.1.0")
        self.assertEqual(bridge.heartbeat_seconds, 5)

    def test_device_id_is_required(self) -> None:
        for device_id in ("", "a b", "x" * 65):
            with self.assertRaises(ValueError):
                CDAPBridge("ws://127.0.0.1:1/cdap", device_id=device_id)

    def test_values_wait_for_the_registration(self) -> None:
        async def exercise() -> list[dict]:
            bridge, sent = offline_bridge()
            await bridge.bulk_update({"temp": 21})
            await bridge.send_log("info", "early")
            self.assertEqual(sent, [])
            self.assertEqual(bridge._widget_values, {"temp": 21})

            bridge._connected = True
            await bridge.bulk_update({"temp": 22, "humidity": 40})
            return sent

        sent = asyncio.run(exercise())
        self.assertEqual(
            sent,
            [{"type": "bulk_update", "payload": {"updates": [{"widget_id": "temp", "value": 22}, {"widget_id": "humidity", "value": 40}]}}],
        )

    def test_command_handler_success_and_failure(self) -> None:
        async def exercise() -> list[dict]:
            bridge, sent = offline_bridge()
            bridge._connected = True
            bridge.add_widget(toggle("heater", "Heater"))

            @bridge.on_command("heater")
            async def handle_heater(**kwargs):
                return kwargs["value"]

            @bridge.on_command("pump")
            def handle_pump(**kwargs):
                raise RuntimeError("pump stuck")

            await bridge._handle_command(
                {
                    "command_id": "command-1",
                    "widget_id": "heater",
                    "action": "set",
                    "value": True,
                }
            )
            await bridge._handle_command({"command_id": "command-2", "widget_id": "pump", "action": "trigger"})
            return sent

        sent = asyncio.run(exercise())
        self.assertEqual(sent[0]["type"], "command_response")
        self.assertEqual(sent[0]["payload"]["command_id"], "command-1")
        self.assertEqual(sent[0]["payload"]["status"], "ok")
        self.assertTrue(sent[0]["payload"]["result"])
        self.assertEqual(sent[1]["type"], "state_update")
        self.assertEqual((sent[1]["payload"]["widget_id"], sent[1]["payload"]["value"]), ("heater", True))
        self.assertEqual(sent[2]["payload"]["status"], "error")
        self.assertEqual(sent[2]["payload"]["error_message"], "pump stuck")

    def test_a_value_that_cannot_be_sent_is_refused(self) -> None:
        async def exercise() -> CDAPBridge:
            bridge, _ = offline_bridge()
            with self.assertRaisesRegex(TypeError, "seen"):
                await bridge.update_state("seen", datetime.now())
            with self.assertRaisesRegex(TypeError, "seen"):
                await bridge.bulk_update({"temp": 21, "seen": datetime.now()})
            return bridge

        self.assertEqual(asyncio.run(exercise())._widget_values, {})

    def test_nan_and_infinity_are_left_out(self) -> None:
        async def exercise() -> tuple[CDAPBridge, list[dict]]:
            bridge, sent = offline_bridge()
            bridge._connected = True
            await bridge.update_state("temp", float("nan"))
            await bridge.bulk_update({"temp": float("inf"), "humidity": 40})
            return bridge, sent

        with self.assertLogs("neodesk_cdap", "WARNING"):
            bridge, sent = asyncio.run(exercise())
        self.assertEqual([m["payload"] for m in sent], [{"updates": [{"widget_id": "humidity", "value": 40}]}])
        self.assertEqual(bridge._widget_values, {"humidity": 40})

    def test_a_result_that_cannot_be_sent_is_answered_with_an_error(self) -> None:
        bridge, sent = offline_bridge()

        @bridge.on_command("clock")
        def handle_clock(**kwargs):
            return datetime.now()

        asyncio.run(bridge._handle_command({"command_id": "command-1", "widget_id": "clock", "action": "trigger"}))
        self.assertEqual(sent[0]["payload"]["status"], "error")
        self.assertIn("datetime", sent[0]["payload"]["error_message"])


async def gateway(ws) -> None:
    """Takes the sign-in and the registration, then only listens."""
    async for raw in ws:
        kind = json.loads(raw)["type"]
        if kind == "auth":
            await ws.send(json.dumps({"type": "auth_result", "payload": {"success": True}}))
        elif kind == "register":
            await ws.send(json.dumps({"type": "registered", "payload": {}}))


class ConnectionTests(unittest.IsolatedAsyncioTestCase):
    async def until(self, condition) -> None:
        async def poll() -> None:
            while not condition():
                await asyncio.sleep(0.01)

        await asyncio.wait_for(poll(), 5)

    async def test_stop_ends_a_connection_and_the_wait_for_the_next(self) -> None:
        async with websockets.serve(gateway, "127.0.0.1", 0, subprotocols=["cdap-v1"]) as server:
            port = server.sockets[0].getsockname()[1]
            bridge = CDAPBridge(f"ws://127.0.0.1:{port}/cdap", device_id="device-1")
            running = asyncio.create_task(bridge.run_async())
            await self.until(lambda: bridge._connected)
            bridge.stop()
            await asyncio.wait_for(running, 5)
            self.assertFalse(bridge._connected)

        # Nothing listens there now: the bridge waits a minute to try again
        bridge.reconnect_seconds = 60
        running = asyncio.create_task(bridge.run_async())
        await self.until(lambda: bridge._reconnect_delay > 60)
        bridge.stop()
        await asyncio.wait_for(running, 5)

    async def test_a_registration_sets_the_wait_back(self) -> None:
        async with websockets.serve(gateway, "127.0.0.1", 0, subprotocols=["cdap-v1"]) as server:
            port = server.sockets[0].getsockname()[1]
            bridge = CDAPBridge(f"ws://127.0.0.1:{port}/cdap", device_id="device-1")
            bridge._reconnect_delay = 300
            connection = asyncio.create_task(bridge._connect_once())
            await self.until(lambda: bridge._connected)
            self.assertEqual(bridge._reconnect_delay, bridge.reconnect_seconds)
            connection.cancel()
            await asyncio.wait([connection])


if __name__ == "__main__":
    unittest.main()
