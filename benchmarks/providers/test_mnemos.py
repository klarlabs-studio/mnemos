"""Tests for the Mnemos benchmark provider's command budget."""

from __future__ import annotations

import os
import unittest
from unittest import mock

from benchmarks.providers import mnemos


class CommandTimeoutTest(unittest.TestCase):
    def test_default_matches_cognee_ingest_budget(self) -> None:
        with mock.patch.dict(os.environ, {}, clear=False):
            os.environ.pop("MNEMOS_BENCH_TIMEOUT", None)
            self.assertEqual(mnemos._command_timeout(), 600.0)

    def test_env_override(self) -> None:
        with mock.patch.dict(os.environ, {"MNEMOS_BENCH_TIMEOUT": "90"}):
            self.assertEqual(mnemos._command_timeout(), 90.0)

    def test_rejects_invalid_values(self) -> None:
        for bad in ("abc", "0", "-5"):
            with self.subTest(value=bad), mock.patch.dict(os.environ, {"MNEMOS_BENCH_TIMEOUT": bad}):
                with self.assertRaises(ValueError):
                    mnemos._command_timeout()

    def test_local_exec_passes_the_budget(self) -> None:
        with mock.patch.dict(os.environ, {"MNEMOS_BENCH_TIMEOUT": "42"}), \
                mock.patch.object(mnemos.subprocess, "run") as run:
            run.return_value = mock.Mock(returncode=0, stdout="", stderr="")
            mnemos._local_exec("mnemos", "version")
            self.assertEqual(run.call_args.kwargs["timeout"], 42.0)


if __name__ == "__main__":
    unittest.main()
