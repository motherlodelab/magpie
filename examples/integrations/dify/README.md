# Dify Custom Tool Integration

Magpie's live `/openapi.json` serves OpenAPI **3.1.0**, while Dify's Custom Tool importer expects OpenAPI **3.0.x**. Use [`magpie-dify-openapi.yaml`](./magpie-dify-openapi.yaml) — a curated OpenAPI 3.0.3 subset whose request schemas match `magpie/api/dto.go` with `additionalProperties: false`.

## Setup

1. In Dify, open **Tools → Custom → Create Custom Tool**.
2. Paste the contents of `magpie-dify-openapi.yaml` and update `servers[0].url` to your Magpie server URL (for example `https://mcp.example.com` behind Caddy/nginx, or `http://host.docker.internal:8080` when Dify runs in Docker on the same host).
3. Under **Authentication**, choose **API Key → Auth Type: Bearer** and enter **only the raw token** (do **not** type the `Bearer ` prefix — Dify prepends `Bearer ` automatically; doubling it causes HTTP 401).
4. Test `magpieProbeUrl` or `magpieScrapeUrl`, then wire them into a Chatflow/Workflow (see [`starter-workflow.yml`](./starter-workflow.yml)).
