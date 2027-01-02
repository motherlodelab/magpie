# LangFlow Custom Component

[`magpie_component.py`](./magpie_component.py) is a zero-dependency LangFlow `Component` (uses Python stdlib `urllib.request` with a 60 s timeout) that calls `POST /api/v1/scrape` or `POST /api/v1/search` on either headless `magpie serve --api` or Magpie Desktop's Local REST API.

## Setup

1. In LangFlow, click **New Custom Component** (or drop `magpie_component.py` into your `LANGFLOW_COMPONENTS_PATH` directory).
2. Paste `magpie_component.py`, set **Magpie Server URL** (default `http://127.0.0.1:8080`), and enter your **Bearer Token** in the `SecretStrInput` field (never hardcode tokens in flow JSON).
3. Choose **scrape** (pass an `http://` or `https://` URL) or **search** (pass a query) and connect the `Result` `Data` output to your downstream prompt or vector-store node.
