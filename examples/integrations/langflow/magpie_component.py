"""Magpie custom component for LangFlow (zero extra Python dependencies).

Connects to either headless `magpie serve --transport http --api` or Magpie Desktop's
Local REST API using Python stdlib `urllib.request`.
"""

from __future__ import annotations

import json
import urllib.error
import urllib.parse
import urllib.request
from typing import Any

from langflow.custom import Component
from langflow.io import DropdownInput, IntInput, MessageTextInput, Output, SecretStrInput
from langflow.schema import Data


def _validate_http_url(raw: str, field_name: str) -> str:
    value = (raw or "").strip()
    parsed = urllib.parse.urlparse(value)
    if parsed.scheme not in ("http", "https") or not parsed.netloc:
        raise ValueError(f"{field_name} must be an absolute http:// or https:// URL")
    return value


class MagpieComponent(Component):
    display_name = "Magpie Scraper"
    description = "Scrape pages into clean Markdown or run web search via a local/self-hosted Magpie server."
    icon = "globe"
    name = "MagpieScraper"

    inputs = [
        MessageTextInput(
            name="base_url",
            display_name="Magpie Server URL",
            value="http://127.0.0.1:8080",
            info="Base URL of `magpie serve --api` or Magpie Desktop Local REST API.",
        ),
        SecretStrInput(
            name="api_token",
            display_name="Bearer Token",
            value="",
            info="Optional for loopback binds without a token; required for remote/authenticated servers.",
        ),
        DropdownInput(
            name="operation",
            display_name="Operation",
            options=["scrape", "search"],
            value="scrape",
        ),
        MessageTextInput(
            name="target",
            display_name="URL or Search Query",
            info="Target http(s) URL (for scrape) or search query (for search).",
        ),
        DropdownInput(
            name="render",
            display_name="Render Mode (scrape)",
            options=["auto", "static", "browser"],
            value="auto",
        ),
        IntInput(
            name="search_limit",
            display_name="Search Limit (search)",
            value=10,
        ),
    ]

    outputs = [
        Output(display_name="Result", name="result", method="run_magpie"),
    ]

    def run_magpie(self) -> Data:
        base = _validate_http_url(self.base_url, "base_url").rstrip("/")
        op = (self.operation or "scrape").strip().lower()
        target = (self.target or "").strip()
        if not target:
            raise ValueError("target URL or search query is required")

        if op == "scrape":
            _validate_http_url(target, "target")
            endpoint = f"{base}/api/v1/scrape"
            payload: dict[str, Any] = {
                "url": target,
                "render": (self.render or "auto").strip(),
            }
        elif op == "search":
            endpoint = f"{base}/api/v1/search"
            limit = int(self.search_limit or 10)
            payload = {
                "query": target,
                "limit": max(1, min(100, limit)),
            }
        else:
            raise ValueError(f"unsupported operation: {op}")

        headers = {
            "Content-Type": "application/json",
            "Accept": "application/json",
        }
        token = (self.api_token or "").strip()
        if token:
            headers["Authorization"] = f"Bearer {token}"

        req = urllib.request.Request(
            endpoint,
            data=json.dumps(payload).encode("utf-8"),
            headers=headers,
            method="POST",
        )
        try:
            with urllib.request.urlopen(req, timeout=60) as resp:
                raw_body = resp.read().decode("utf-8")
        except urllib.error.HTTPError as exc:
            detail = exc.read().decode("utf-8", errors="replace")[:300]
            raise RuntimeError(f"Magpie HTTP {exc.code}: {detail}") from exc
        except urllib.error.URLError as exc:
            raise RuntimeError(f"Magpie connection error: {exc.reason}") from exc

        parsed = json.loads(raw_body)
        text = parsed.get("markdown") or parsed.get("content") or json.dumps(parsed)
        return Data(data=parsed, text=text)
