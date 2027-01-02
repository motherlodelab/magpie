#!/usr/bin/env node
// Magpie exec-exporter: JSONL → Supabase PostgREST bulk upsert (Node >= 20, zero deps).
// Normalizes heterogeneous objects in each batch to the union of keys (null-filled)
// to prevent PostgREST PGRST102 ("All object keys must match").
import readline from "node:readline";

const TABLE_RE = /^[A-Za-z_][A-Za-z0-9_]*$/;

const baseUrl = (process.env.SUPABASE_URL || "").trim().replace(/\/+$/, "");
const apiKey = (process.env.SUPABASE_KEY || process.env.SUPABASE_SERVICE_ROLE_KEY || "").trim();
const table = (process.env.SUPABASE_TABLE || "").trim();
const onConflict = (process.env.SUPABASE_ON_CONFLICT || "").trim();
const batchSizeRaw = Number.parseInt(process.env.SUPABASE_BATCH_SIZE || "100", 10);
const batchSize = Number.isFinite(batchSizeRaw) && batchSizeRaw >= 1 && batchSizeRaw <= 1000 ? batchSizeRaw : 100;
const maxRetriesEnv = (process.env.SUPABASE_MAX_RETRIES ?? "").trim();
let maxRetries = 3;
if (maxRetriesEnv !== "") {
  if (!/^[0-9]+$/.test(maxRetriesEnv)) {
    console.error(`supabase-rest.mjs: invalid SUPABASE_MAX_RETRIES: ${maxRetriesEnv} (expected 0..10)`);
    process.exit(2);
  }
  const parsed = Number.parseInt(maxRetriesEnv, 10);
  if (!Number.isFinite(parsed) || parsed < 0 || parsed > 10) {
    console.error(`supabase-rest.mjs: SUPABASE_MAX_RETRIES out of range: ${parsed} (expected 0..10)`);
    process.exit(2);
  }
  maxRetries = parsed;
}

if (!baseUrl || (!baseUrl.startsWith("https://") && !baseUrl.startsWith("http://"))) {
  console.error("supabase-rest.mjs: SUPABASE_URL must be an http(s):// URL");
  process.exit(2);
}
if (!apiKey) {
  console.error("supabase-rest.mjs: SUPABASE_KEY (or SUPABASE_SERVICE_ROLE_KEY) is required");
  process.exit(2);
}
if (!TABLE_RE.test(table)) {
  console.error(`supabase-rest.mjs: invalid SUPABASE_TABLE identifier: ${table || "(empty)"}`);
  process.exit(2);
}
if (onConflict && !/^[A-Za-z_][A-Za-z0-9_]*(,[A-Za-z_][A-Za-z0-9_]*)*$/.test(onConflict)) {
  console.error(`supabase-rest.mjs: invalid SUPABASE_ON_CONFLICT column list: ${onConflict}`);
  process.exit(2);
}

const endpoint = new URL(`${baseUrl}/rest/v1/${table}`);
if (onConflict) {
  endpoint.searchParams.set("on_conflict", onConflict);
}

function normalizeBatch(rows) {
  const keys = new Set();
  for (const row of rows) {
    for (const k of Object.keys(row)) {
      keys.add(k);
    }
  }
  const ordered = [...keys];
  return rows.map((row) => {
    const out = {};
    for (const k of ordered) {
      out[k] = Object.prototype.hasOwnProperty.call(row, k) ? row[k] : null;
    }
    return out;
  });
}

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

async function flushBatch(rows) {
  if (rows.length === 0) return;
  const payload = JSON.stringify(normalizeBatch(rows));
  for (let attempt = 0; attempt <= maxRetries; attempt++) {
    const resp = await fetch(endpoint, {
      method: "POST",
      headers: {
        apikey: apiKey,
        Authorization: `Bearer ${apiKey}`,
        "Content-Type": "application/json",
        Prefer: "resolution=merge-duplicates,return=minimal",
      },
      body: payload,
      signal: AbortSignal.timeout(30_000),
    });
    if (resp.ok) {
      return;
    }
    const body = await resp.text().catch(() => "");
    const retryable = resp.status === 429 || (resp.status >= 500 && resp.status <= 599);
    if (!retryable || attempt === maxRetries) {
      throw new Error(`HTTP ${resp.status}: ${body.slice(0, 300)}`);
    }
    const retryAfter = resp.headers.get("retry-after");
    let delayMs = Math.min(5000, 200 * 2 ** attempt);
    if (retryAfter) {
      const sec = Number.parseFloat(retryAfter);
      if (Number.isFinite(sec) && sec >= 0) {
        delayMs = Math.min(30_000, Math.round(sec * 1000));
      }
    }
    await sleep(delayMs);
  }
}

async function main() {
  const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });
  let batch = [];
  let lineNo = 0;
  for await (const raw of rl) {
    lineNo++;
    const line = raw.trim();
    if (!line) continue;
    let obj;
    try {
      obj = JSON.parse(line);
    } catch (err) {
      console.error(`supabase-rest.mjs: invalid JSON on line ${lineNo}: ${err.message}`);
      process.exit(1);
    }
    if (obj === null || typeof obj !== "object" || Array.isArray(obj)) {
      console.error(`supabase-rest.mjs: line ${lineNo} must be a JSON object`);
      process.exit(1);
    }
    batch.push(obj);
    if (batch.length >= batchSize) {
      await flushBatch(batch);
      batch = [];
    }
  }
  await flushBatch(batch);
}

main().catch((err) => {
  console.error(`supabase-rest.mjs: ${err.message}`);
  process.exit(1);
});
