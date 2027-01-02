# n8n Integration Templates

Two zero-install n8n workflow templates using built-in `n8n-nodes-base.httpRequest` (v4.2) with Generic **Bearer Auth** credentials:

- [`scrape-to-webhook.json`](./scrape-to-webhook.json) — calls `POST /api/v1/scrape` and forwards the cleaned Markdown & metadata to a downstream webhook.
- [`crawl-and-poll.json`](./crawl-and-poll.json) — starts an async `POST /api/v1/crawl`, polls `status_url` every 5 seconds until `completed`, and downloads the extracted page records from `records_url`.

## Setup

1. Start Magpie's REST API (`magpie serve --transport http --api --token-file /path/to/serve.token`) or enable **Local REST API** in Magpie Desktop → Settings → API.
2. In n8n, create a **Bearer Auth** (`httpBearerAuth`) credential named `Magpie Bearer Token` containing your server token.
3. Import either JSON file into n8n (**Workflows → Import from File**), bind the HTTP Request nodes to your `Magpie Bearer Token` credential, and update `magpieBaseUrl` in the first `Set` node.

## Native community node (`n8n-nodes-magpie`)

If you prefer a dedicated n8n node, `@motherlodelab/magpie` ships `n8n-nodes-magpie/Magpie.node.ts` covering `scrape`, `extract`, `crawl`, and `map` operations. For endpoints beyond those four (such as `search`, `probe`, `brand`, `research`, or `archive/search`), use the built-in HTTP Request node pattern shown above.
