"""Bridge configs and SDK options name their units (the formats standard)."""

import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from neodesk_cdap import CDAPBridge, renamed_key  # noqa: E402


class RenamedKeyTest(unittest.TestCase):
    def test_an_old_key_is_named_with_the_new_one(self):
        cfg = {"cdap": {"heartbeat_seconds": 15}, "sources": [{"poll_interval_sec": 300}]}
        self.assertEqual(
            renamed_key(cfg),
            "poll_interval_sec is now named poll_interval_seconds",
        )

    def test_a_config_with_the_new_keys_passes(self):
        cfg = {"cdap": {"heartbeat_seconds": 15}, "snmp": {"timeout_seconds": 5, "poll_interval_seconds": 10}}
        self.assertIsNone(renamed_key(cfg))


if __name__ == "__main__":
    unittest.main()
