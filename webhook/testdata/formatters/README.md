# Webhook Formatter Fixtures

Transcribed wire-contract fixtures for `webhook.Format` / `webhook.FormatWithOptions`.
Date transcribed: **2026-12-28**

All fixtures use the same canonical input:
- `event`: `"watch.changed"`
- `timestamp`: `"2026-12-28T12:00:00Z"`
- `data`: `{"url":"https://example.com/pricing","changed":true,"old_hash":"aaa111","new_hash":"bbb222","diff":"- 10\n+ 20"}`
- `routing_key` (PagerDuty only): `"rk_test_0123456789abcdef"`

## Source Documentation

| Fixture | Target | Vendor Documentation URL | Date |
| :-- | :-- | :-- | :-- |
| `generic.json` | `generic` | Magpie v2 webhook envelope (`{type, timestamp, data}`) | 2026-12-28 |
| `slack.json` | `slack` | https://api.slack.com/messaging/webhooks & https://api.slack.com/reference/block-kit/blocks | 2026-12-28 |
| `discord.json` | `discord` | https://discord.com/developers/docs/resources/webhook#execute-webhook | 2026-12-28 |
| `teams.json` | `teams` | https://learn.microsoft.com/en-us/microsoftteams/platform/webhooks-and-connectors/how-to/connectors-using | 2026-12-28 |
| `pagerduty.json` | `pagerduty` | https://developer.pagerduty.com/docs/send-an-alert-event | 2026-12-28 |
