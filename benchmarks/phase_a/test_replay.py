"""Tests for replaying a Phase A run from its response cache (#630).

Run with: python3 -m unittest benchmarks.phase_a.test_replay

A replay re-answers and re-judges a finished run in a fresh directory, where
every model response must come from the cache, then compares its report with
the run's own. Everything here is synthetic: one invented haystack, a fake
model layer, and no network. A model call during a replay fails the test.
"""

from __future__ import annotations

import argparse
import json
import sqlite3
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from benchmarks.phase_a import llm, run
from benchmarks.phase_a.datasets import Haystack, Question, Session

HAYSTACK = Haystack(
    id="h1",
    benchmark="locomo",
    sessions=[Session("s1", "2026-01-01", "Ana owns the billing queue. The queue drains every five minutes.")],
    questions=[
        Question("q1", "Who owns the billing queue?", "Ana", "single-hop", "2026-01-02", ["s1"]),
        Question("q2", "Which region hosts the billing queue?", "eu-west-1", "single-hop", "2026-01-02", ["s1"]),
    ],
)


def fake_answer(model: str, messages: list[dict]) -> tuple[str, float]:
    """Headless-Claude stand-in (text, cost): answers q1, declines q2."""
    return ("Ana" if "Who owns" in messages[-1]["content"] else "I don't know."), 0.0


def fake_judge(self, body: dict, endpoint: str, auth: bool) -> dict:
    """Ollama stand-in: CORRECT when the model answer matches the reference."""
    user = body["messages"][-1]["content"]
    ref = user.split("Reference answer: ")[1].split("\n")[0]
    ans = user.split("Model answer: ")[1].split("\n")[0]
    return {"choices": [{"message": {"content": "CORRECT" if ref == ans else "WRONG"}}]}


def no_call(*args, **kwargs):
    raise AssertionError("a replay made a model call")


class Replay(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.out = Path(self.tmp.name)
        self.patches = [
            mock.patch.object(run, "load_selected", lambda d: [HAYSTACK]),
            mock.patch.object(run, "MODELS", run.PROFILES["claude"]["models"]),
            mock.patch.object(run, "EXTRACTOR", run.PROFILES["claude"]["extractor"]),
        ]
        for p in self.patches:
            p.start()
        (self.out / "synth").mkdir()
        (self.out / "synth" / "selection.json").write_text(json.dumps({"questions": {"locomo": ["q1", "q2"]}}))
        with mock.patch.object(llm.claude_cli, "complete", fake_answer), \
                mock.patch.object(llm.Client, "_post", fake_judge):
            for stage in (run.cmd_answer, run.cmd_judge, run.cmd_report):
                stage(self.args())
        self.source = json.loads((self.out / "synth" / "report.json").read_text())

    def tearDown(self):
        for p in self.patches:
            p.stop()
        self.tmp.cleanup()

    def args(self, **kw) -> argparse.Namespace:
        base = dict(out=str(self.out), run="synth", systems=["bm25", "full-context"], workers=1,
                    budget=1.0, allow_spend=False)
        return argparse.Namespace(**(base | kw))

    def test_replays_a_cached_run_without_a_model_call(self):
        with mock.patch.object(llm.claude_cli, "complete", no_call), mock.patch.object(llm.Client, "_post", no_call):
            status = run.cmd_replay(self.args())
        self.assertEqual(status, 0)
        replayed = json.loads((self.out / "synth.replay" / "report.json").read_text())
        self.assertEqual(run.comparable(replayed), run.comparable(self.source))
        # The source run is left as it was.
        self.assertTrue((self.out / "synth" / "answers.jsonl").exists())

    def test_a_second_replay_gives_the_same_report(self):
        with mock.patch.object(llm.claude_cli, "complete", no_call), mock.patch.object(llm.Client, "_post", no_call):
            self.assertEqual(run.cmd_replay(self.args()), 0)
            first = (self.out / "synth.replay" / "report.json").read_text()
            self.assertEqual(run.cmd_replay(self.args()), 0)
        self.assertEqual((self.out / "synth.replay" / "report.json").read_text(), first)

    def test_a_cache_miss_fails_instead_of_calling(self):
        db = sqlite3.connect(self.out / "llm-cache.sqlite")
        db.execute("DELETE FROM responses WHERE key = (SELECT key FROM responses LIMIT 1)")
        db.commit()
        db.close()
        with mock.patch.object(llm.claude_cli, "complete", no_call), mock.patch.object(llm.Client, "_post", no_call):
            status = run.cmd_replay(self.args())
        self.assertNotEqual(status, 0)

    def test_allow_spend_fills_a_miss(self):
        db = sqlite3.connect(self.out / "llm-cache.sqlite")
        db.execute("DELETE FROM responses WHERE key = (SELECT key FROM responses LIMIT 1)")
        db.commit()
        db.close()
        with mock.patch.object(llm.claude_cli, "complete", fake_answer), \
                mock.patch.object(llm.Client, "_post", fake_judge):
            status = run.cmd_replay(self.args(allow_spend=True))
        self.assertEqual(status, 0)

    def test_a_changed_result_is_reported(self):
        # A run whose stored report no longer matches what its cache replays.
        verdicts = self.out / "synth" / "report.json"
        changed = json.loads(verdicts.read_text())
        changed["summary"]["locomo"]["bm25"] = -1.0
        verdicts.write_text(json.dumps(changed))
        with mock.patch.object(llm.claude_cli, "complete", no_call), mock.patch.object(llm.Client, "_post", no_call):
            status = run.cmd_replay(self.args())
        self.assertNotEqual(status, 0)


class RunName(unittest.TestCase):
    """cmd_replay deletes <out>/<run>.replay, so a run name must stay one plain
    directory name inside --out: no separator, no "..", nothing absolute."""

    def test_refuses_a_run_name_that_leaves_out(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "out"
            out.mkdir()
            # A finished run outside --out, and a directory beside it that a
            # replay of "../keep" would delete as keep.replay.
            for d in (Path(tmp) / "keep", out / "a" / "b"):
                d.mkdir(parents=True)
                (d / "report.json").write_text("{}")
                (d / "answers.jsonl").write_text("")
            keep = Path(tmp) / "keep.replay"
            keep.mkdir()
            (keep / "precious").write_text("x")
            for name in ("../keep", "..", "a/b", "a\\b", str(Path(tmp) / "keep"), "", ".", "x/..", "..\\keep"):
                args = argparse.Namespace(out=str(out), run=name, systems=[], workers=1, budget=1.0, allow_spend=False)
                with mock.patch.object(llm.claude_cli, "complete", no_call), mock.patch.object(llm.Client, "_post", no_call):
                    self.assertEqual(run.cmd_replay(args), 2, f"run name {name!r} was not refused")
            self.assertTrue((keep / "precious").exists(), "a replay removed a directory outside --out")


class Offline(unittest.TestCase):
    def test_offline_client_raises_on_a_miss_and_never_calls(self):
        with tempfile.TemporaryDirectory() as tmp:
            client = llm.Client(str(Path(tmp) / "c.sqlite"), 1.0, offline=True)
            with mock.patch.object(llm.claude_cli, "complete", no_call):
                with self.assertRaises(llm.CacheMiss):
                    client.complete(run.PROFILES["claude"]["models"]["answerer"], [{"role": "user", "content": "x"}])


if __name__ == "__main__":
    unittest.main()
