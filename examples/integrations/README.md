# Magpie Automation & AI Platform Integrations

Every template in this directory connects to either:
- **Headless server:** `magpie serve --transport http --api --token-file /path/to/serve.token` (see [`docs/server.md`](../../docs/server.md)), or
- **Magpie Desktop Local REST API:** enable Local API in Magpie Desktop → Settings → API (`http://127.0.0.1:<port>`).

No template contains hardcoded API tokens; configure your Bearer token in the platform's credential store.

| Platform | Files | Highlights |
| :--- | :--- | :--- |
| **n8n** | [`n8n/`](./n8n/README.md) | Two drop-in JSON workflows (`scrape-to-webhook.json`, `crawl-and-poll.json`) using built-in HTTP Request nodes (`httpBearerAuth`), plus reference to `@motherlodelab/magpie`'s `n8n-nodes-magpie` custom node. |
| **Dify** | [`dify/`](./dify/README.md) | Curated OpenAPI 3.0.3 schema (`magpie-dify-openapi.yaml`, `additionalProperties: false`) + starter workflow YAML. |
| **LangFlow** | [`langflow/`](./langflow/README.md) | Zero-dependency Python custom `Component` (`magpie_component.py`) using stdlib `urllib.request`. |
