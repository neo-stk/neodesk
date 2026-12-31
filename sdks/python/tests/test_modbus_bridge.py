"""The Modbus bridge's commands, without a gateway or a device."""

from __future__ import annotations

import asyncio
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[3] / "bridges" / "modbus"))

import bridge_modbus  # noqa: E402


class Device:
    """Stands in for the Modbus client and keeps what is written."""

    def __init__(self) -> None:
        self.written: list[list[int]] = []

    async def write_registers(self, address: int, registers: list[int], device_id: int) -> SimpleNamespace:
        self.written.append(registers)
        return SimpleNamespace(isError=lambda: False)


def write(register: dict, value: object) -> tuple[object, list[list[int]]]:
    device = Device()
    bridge = SimpleNamespace(client=device, mcfg={})
    reg = {"widget_id": "setpoint", "address": 7, **register}
    result = asyncio.run(bridge_modbus.ModbusBridge._write_register(bridge, reg, value))
    return result, device.written


SLIDER = {"widget": "slider", "min": 0, "max": 60}


@pytest.mark.parametrize("value", [0, 45, "45", 60])
def test_a_value_within_the_range_is_written(value: object) -> None:
    result, written = write(SLIDER, value)
    assert result == float(value) and written == [[int(float(value))]]


@pytest.mark.parametrize(
    ("register", "value"),
    [
        (SLIDER, 500),
        (SLIDER, -1),
        (SLIDER, "nan"),
        (SLIDER, "inf"),
        ({"widget": "slider"}, 101),
        ({"widget": "slider", "min": None, "max": None}, -1),
        (SLIDER, None),
        (SLIDER, [1]),
        ({"widget": "text", "max": 10}, 11),
    ],
)
def test_a_value_outside_the_range_is_refused(register: dict, value: object) -> None:
    device = Device()
    bridge = SimpleNamespace(client=device, mcfg={})
    reg = {"widget_id": "setpoint", "address": 7, **register}
    with pytest.raises(ValueError, match="setpoint"):
        asyncio.run(bridge_modbus.ModbusBridge._write_register(bridge, reg, value))
    assert device.written == []


def test_a_register_without_a_range_takes_any_number() -> None:
    assert write({"widget": "text"}, 5000)[1] == [[5000]]
