"""Cognee (self-hosted REST server) provider adapter.

Talks to a self-hosted Cognee API server (``cognee/cognee`` image,
``uvicorn cognee.api.client:app``):

- POST /api/v1/remember — ingest text and build the graph (add + cognify +
  improve) in one blocking call; multipart form, one ``raw_data`` field per
  item, ``datasetName`` for the target dataset
- POST /api/v1/recall   — retrieve from the dataset; ``searchType: CHUNKS``
  pins raw chunk retrieval, so the suites score retrieval, not an LLM answer
- GET  /api/v1/conflicts — the FactConflict nodes improve()'s conflict review
  stored for a dataset, each with its competing facts
- GET  /api/v1/datasets, DELETE /api/v1/datasets/{id} — resolve and wipe the
  per-case dataset (used for reset)
- GET  /health — liveness

Auth: since 1.6.x the server requires it by default. For a single-user local
run, start it with ENABLE_BACKEND_ACCESS_CONTROL=false. COGNEE_API_KEY is sent as ``X-Api-Key`` (Cognee
Cloud and API-key auth); COGNEE_TOKEN as a Bearer token (``/auth/login``).

Contradictions: Cognee is the one competitor here with a documented conflict
mechanism. Since 1.6.6, improve()'s ``review_conflicts`` stage (on by default,
and run by remember()) asks the LLM to compare facts about one attribute of one
entity drawn from at least two documents, and stores each disagreement it
accepts as a FactConflict. It is skipped when the server has no LLM or
EDGE_EVIDENCE_ENABLED is off, so a run with neither scores zero here for a
configuration reason, not an architectural one. With Ollama it is also skipped
for every entity unless OLLAMA_NUM_CTX is raised: the review budget is half the
LLM's token ceiling, which for Ollama is OLLAMA_NUM_CTX (default 2048), and the
review prompt alone is larger than the resulting ~1000 tokens. Set
OLLAMA_NUM_CTX=16384 or more. The same value bounds graph extraction. Small
local models also often fail the review's structured-output validation, which
Cognee logs as "Conflict review failed for entities". Each FactConflict's facts are
reported pairwise as contradictions, as text, so the suite's text matching maps
them back to the input facts.

Ingest is batched: add() buffers and the next query() sends everything pending
in one remember() call. Conflict review only compares facts from different
documents, so each buffered item is its own ``raw_data`` entry — its own
document — rather than one joined block. One call per case also keeps the LLM
cost of cognify and improve per case, not per fact.

Connection: set COGNEE_URL (default http://localhost:8000). The adapter raises
a clear error if the server is not reachable rather than silently passing.
"""

from __future__ import annotations

import os
import uuid
from itertools import combinations
from typing import Any

import httpx

from . import QueryResult

# Cognee's recall caps top_k server-side; 50 matches the other adapters.
_TOP_K = 50
# remember() runs cognify and improve, both LLM-bound, before it returns.
_REMEMBER_TIMEOUT = 600.0


class CogneeProvider:
    name = "cognee"

    def __init__(
        self,
        base_url: str | None = None,
        api_key: str | None = None,
        token: str | None = None,
        client: httpx.Client | None = None,
    ):
        self.base_url = (
            base_url or os.environ.get("COGNEE_URL", "http://localhost:8000")
        ).rstrip("/")
        self.api_key = api_key if api_key is not None else os.environ.get("COGNEE_API_KEY", "")
        self.token = token if token is not None else os.environ.get("COGNEE_TOKEN", "")
        self._client = client or httpx.Client()
        self._alive = False
        self._pending: list[str] = []
        self._dataset_name = _new_dataset_name()
        self._dataset_id: str | None = None

    def _headers(self) -> dict[str, str]:
        h: dict[str, str] = {}
        if self.api_key:
            h["X-Api-Key"] = self.api_key
        if self.token:
            h["Authorization"] = f"Bearer {self.token}"
        return h

    def _url(self, path: str) -> str:
        return f"{self.base_url}{path}"

    def _check_alive(self) -> None:
        if self._alive:
            return
        try:
            r = self._client.get(self._url("/health"), headers=self._headers(), timeout=5)
        except httpx.HTTPError as exc:
            raise RuntimeError(
                f"Cognee not reachable at {self.base_url}: {exc}. "
                "Start the server (docker run -p 8000:8000 cognee/cognee:main) or set COGNEE_URL."
            ) from exc
        if r.status_code >= 500:
            raise RuntimeError(f"Cognee health returned {r.status_code}")
        self._alive = True

    def reset(self) -> None:
        dataset_id = self._dataset_id or self._lookup_dataset_id()
        if dataset_id:
            try:
                self._client.delete(
                    self._url(f"/api/v1/datasets/{dataset_id}"),
                    headers=self._headers(),
                    timeout=60,
                )
            except httpx.HTTPError:
                pass
        self._pending = []
        self._dataset_name = _new_dataset_name()
        self._dataset_id = None

    def add(self, content: str, metadata: dict[str, Any] | None = None) -> str:
        # Deferred to the next query; see the module docstring. Cognee assigns
        # data ids inside remember(), so there is no upstream id to return yet.
        self._pending.append(content)
        return ""

    def _flush(self) -> None:
        if not self._pending:
            return
        self._check_alive()
        fields: list[tuple[str, str]] = [("raw_data", text) for text in self._pending]
        fields += [
            ("datasetName", self._dataset_name),
            # Block until the graph is built, so the query sees it.
            ("run_in_background", "false"),
            # Run improve(), which holds the conflict review.
            ("self_improvement", "true"),
        ]
        # A (None, value) part is a plain form field. A bare string would be
        # sent as a file upload named "upload", which Cognee rejects with 400.
        form = [(name, (None, value)) for name, value in fields]
        r = self._client.post(
            self._url("/api/v1/remember"),
            files=form,
            headers=self._headers(),
            timeout=_REMEMBER_TIMEOUT,
        )
        r.raise_for_status()
        self._pending = []

    def _lookup_dataset_id(self) -> str | None:
        try:
            r = self._client.get(self._url("/api/v1/datasets"), headers=self._headers(), timeout=30)
            r.raise_for_status()
        except httpx.HTTPError:
            return None
        for ds in r.json() or []:
            if ds.get("name") == self._dataset_name:
                self._dataset_id = str(ds.get("id", "")) or None
                return self._dataset_id
        return None

    def query(self, question: str) -> QueryResult:
        self._flush()
        self._check_alive()
        r = self._client.post(
            self._url("/api/v1/recall"),
            json={
                "query": question,
                "searchType": "CHUNKS",
                "datasets": [self._dataset_name],
                "topK": _TOP_K,
            },
            headers=self._headers(),
            timeout=120,
        )
        r.raise_for_status()
        memories = [_memory(entry) for entry in r.json() or []]
        memories = [m for m in memories if m["content"]]
        return QueryResult(
            answer="",
            memories=memories,
            contradictions=self._contradictions(),
            evidence_ids=[m["id"] for m in memories if m["id"]],
        )

    def _contradictions(self) -> list[dict]:
        dataset_id = self._dataset_id or self._lookup_dataset_id()
        if not dataset_id:
            return []
        r = self._client.get(
            self._url("/api/v1/conflicts"),
            params={"dataset_id": dataset_id},
            headers=self._headers(),
            timeout=60,
        )
        r.raise_for_status()
        out: list[dict] = []
        for conflict in r.json() or []:
            facts = [f for f in conflict.get("facts") or [] if f.get("text")]
            for a, b in combinations(facts, 2):
                out.append(
                    {
                        "id": str(conflict.get("id", "")),
                        "text_a": a["text"],
                        "text_b": b["text"],
                        "between": [str(a.get("id", "")), str(b.get("id", ""))],
                        "status": conflict.get("status", ""),
                    }
                )
        return out


def _new_dataset_name() -> str:
    return f"bench_{uuid.uuid4().hex[:8]}"


def _memory(entry: dict[str, Any]) -> dict[str, Any]:
    """Map one recall result (a graph entry for CHUNKS) to the harness shape."""
    raw = entry.get("raw") or {}
    return {
        "id": str(raw.get("id") or entry.get("id") or ""),
        "content": entry.get("text") or raw.get("text") or "",
        "metadata": entry.get("metadata") or {},
        "score": entry.get("score") or 0.0,
    }
