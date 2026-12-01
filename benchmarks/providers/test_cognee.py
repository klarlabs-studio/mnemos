"""Offline tests for the Cognee adapter, against a mocked HTTP transport.

They pin the request contract (what is sent where) and the mapping of Cognee's
responses to the harness shape. They cannot show the live server agrees; a run
against a real server is what does that.
"""

from __future__ import annotations

import json
import sys
import unittest
from pathlib import Path
from urllib.parse import parse_qs

import httpx

sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

from benchmarks.providers.cognee import CogneeProvider  # noqa: E402

DATASET_ID = "11111111-1111-1111-1111-111111111111"


class FakeCognee:
    """Records requests and answers like a Cognee server would."""

    def __init__(self, conflicts: list[dict] | None = None):
        self.requests: list[httpx.Request] = []
        self.conflicts = conflicts or []
        self.dataset_name: str | None = None

    def __call__(self, request: httpx.Request) -> httpx.Response:
        self.requests.append(request)
        path = request.url.path
        if path == "/health":
            return httpx.Response(200, json={"status": "ok"})
        if path == "/api/v1/remember":
            fields = _form_fields(request)
            self.dataset_name = fields["datasetName"][0]
            return httpx.Response(200, json={"status": "completed"})
        if path == "/api/v1/recall":
            return httpx.Response(
                200,
                json=[
                    {"source": "graph", "kind": "chunk", "search_type": "CHUNKS",
                     "text": "The deploy freeze starts Friday.", "score": 0.9,
                     "raw": {"id": "chunk-1"}},
                    {"source": "graph", "kind": "chunk", "search_type": "CHUNKS",
                     "text": "", "raw": {"id": "empty"}},
                ],
            )
        if path == "/api/v1/datasets":
            return httpx.Response(200, json=[{"id": DATASET_ID, "name": self.dataset_name}])
        if path == "/api/v1/conflicts":
            return httpx.Response(200, json=self.conflicts)
        if path == f"/api/v1/datasets/{DATASET_ID}" and request.method == "DELETE":
            return httpx.Response(204)
        return httpx.Response(404)

    def paths(self) -> list[str]:
        return [f"{r.method} {r.url.path}" for r in self.requests]


def _form_fields(request: httpx.Request) -> dict[str, list[str]]:
    """Parse a multipart body into {name: [values]}.

    Fails on a part that carries a filename: Cognee validates raw_data and
    datasetName as strings and rejects a file part with 400.
    """
    content_type = request.headers["content-type"]
    boundary = content_type.split("boundary=")[1].encode()
    fields: dict[str, list[str]] = {}
    for part in request.content.split(b"--" + boundary):
        head, _, body = part.partition(b"\r\n\r\n")
        if b'name="' not in head:
            continue
        name = head.split(b'name="')[1].split(b'"')[0].decode()
        if b"filename=" in head:
            raise AssertionError(f"form field {name!r} was sent as a file upload")
        fields.setdefault(name, []).append(body.rstrip(b"\r\n").decode())
    return fields


def _provider(fake: FakeCognee, **kw) -> CogneeProvider:
    client = httpx.Client(transport=httpx.MockTransport(fake))
    return CogneeProvider(base_url="https://cognee.test", client=client, api_key="", token="", **kw)


class CogneeProviderTest(unittest.TestCase):
    def test_add_defers_until_query_then_sends_each_fact_as_its_own_document(self):
        fake = FakeCognee()
        p = _provider(fake)
        p.add("Alice leads Acme.")
        p.add("Bob leads Acme.")
        self.assertEqual(fake.requests, [], "add must not call the server")

        p.query("who leads Acme?")
        remember = next(r for r in fake.requests if r.url.path == "/api/v1/remember")
        fields = _form_fields(remember)
        # Conflict review compares facts across documents, so the facts must
        # not be joined into one entry.
        self.assertEqual(fields["raw_data"], ["Alice leads Acme.", "Bob leads Acme."])
        self.assertEqual(fields["run_in_background"], ["false"])
        self.assertEqual(fields["self_improvement"], ["true"])

        # A second query with nothing new pending must not re-ingest.
        p.query("again?")
        self.assertEqual(fake.paths().count("POST /api/v1/remember"), 1)

    def test_query_pins_chunk_retrieval_on_the_case_dataset_and_maps_results(self):
        fake = FakeCognee()
        p = _provider(fake)
        p.add("The deploy freeze starts Friday.")
        result = p.query("when does the freeze start?")

        recall = next(r for r in fake.requests if r.url.path == "/api/v1/recall")
        body = json.loads(recall.content)
        self.assertEqual(body["searchType"], "CHUNKS")
        self.assertEqual(body["datasets"], [fake.dataset_name])
        self.assertEqual(body["query"], "when does the freeze start?")

        self.assertEqual(
            result.memories,
            [{"id": "chunk-1", "content": "The deploy freeze starts Friday.", "metadata": {}, "score": 0.9}],
        )
        self.assertEqual(result.evidence_ids, ["chunk-1"])

    def test_fact_conflicts_become_pairwise_text_contradictions(self):
        fake = FakeCognee(
            conflicts=[{
                "id": "c-1", "status": "unresolved", "text": "Acme's CEO",
                "facts": [
                    {"id": "f-1", "text": "Acme is led by CEO Alice."},
                    {"id": "f-2", "text": "Acme is led by CEO Bob."},
                    {"id": "f-3", "text": "Acme is led by CEO Carol."},
                ],
            }]
        )
        p = _provider(fake)
        p.add("Acme is led by CEO Alice.")
        result = p.query("what contradictions exist?")

        conflicts = next(r for r in fake.requests if r.url.path == "/api/v1/conflicts")
        self.assertEqual(parse_qs(conflicts.url.query.decode())["dataset_id"], [DATASET_ID])
        pairs = {(c["text_a"], c["text_b"]) for c in result.contradictions}
        self.assertEqual(
            pairs,
            {
                ("Acme is led by CEO Alice.", "Acme is led by CEO Bob."),
                ("Acme is led by CEO Alice.", "Acme is led by CEO Carol."),
                ("Acme is led by CEO Bob.", "Acme is led by CEO Carol."),
            },
        )

    def test_reset_deletes_the_dataset_and_starts_a_fresh_one(self):
        fake = FakeCognee()
        p = _provider(fake)
        p.add("x")
        p.query("q")
        first = fake.dataset_name
        p.reset()
        self.assertIn(f"DELETE /api/v1/datasets/{DATASET_ID}", fake.paths())
        p.add("y")
        p.query("q")
        self.assertNotEqual(fake.dataset_name, first)

    def test_auth_headers_are_sent_when_configured(self):
        fake = FakeCognee()
        client = httpx.Client(transport=httpx.MockTransport(fake))
        p = CogneeProvider(base_url="https://cognee.test", client=client, api_key="k", token="t")
        p.add("x")
        p.query("q")
        for r in fake.requests:
            self.assertEqual(r.headers.get("x-api-key"), "k")
            self.assertEqual(r.headers.get("authorization"), "Bearer t")

    def test_unreachable_server_raises_instead_of_scoring_zero(self):
        def refuse(request: httpx.Request) -> httpx.Response:
            raise httpx.ConnectError("refused", request=request)

        client = httpx.Client(transport=httpx.MockTransport(refuse))
        p = CogneeProvider(base_url="https://cognee.test", client=client, api_key="", token="")
        p.add("x")
        with self.assertRaisesRegex(RuntimeError, "Cognee not reachable"):
            p.query("q")


if __name__ == "__main__":
    unittest.main()
