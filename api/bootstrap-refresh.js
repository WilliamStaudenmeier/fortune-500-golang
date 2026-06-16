const fs = require("node:fs/promises");
const path = require("node:path");

const FINNHUB_BASE = (process.env.FINNHUB_BASE_URL || "https://finnhub.io/api/v1").replace(/\/$/, "");
const FINNHUB_API_KEY = process.env.FINNHUB_API_KEY || "";
const FORTUNE_DATA_PATH = process.env.FORTUNE_DATA_PATH || "fortune500.json";

const CACHE_TTL_MS = 120 * 1000;
const QUOTE_TTL_MS = 120 * 1000;

const state = {
  bootstrap: null,
  bootstrapExpiresAt: 0,
  quoteCache: new Map(),
};

function nowEpochMs() {
  return Date.now();
}

async function readFortuneRows() {
  const filePath = path.join(process.cwd(), FORTUNE_DATA_PATH);
  const raw = await fs.readFile(filePath, "utf8");
  const rows = JSON.parse(raw);
  return rows
    .filter((row) => Number(row.rank) > 0 && Number(row.rank) <= 500 && (row.ticker || "").trim())
    .sort((a, b) => Number(a.rank) - Number(b.rank));
}

async function fetchFinnhubQuote(symbol) {
  const key = String(symbol || "").trim().toUpperCase();
  if (!key) {
    return null;
  }

  const cached = state.quoteCache.get(key);
  if (cached && nowEpochMs() < cached.expiresAt) {
    return cached.payload;
  }

  if (!FINNHUB_API_KEY) {
    return null;
  }

  const response = await fetch(`${FINNHUB_BASE}/quote?symbol=${encodeURIComponent(key)}&token=${encodeURIComponent(FINNHUB_API_KEY)}`);
  if (!response.ok) {
    throw new Error(`Finnhub quote failed for ${key} (${response.status})`);
  }

  const payload = await response.json();
  state.quoteCache.set(key, { payload, expiresAt: nowEpochMs() + QUOTE_TTL_MS });
  return payload;
}

function marketCapUsd(row) {
  const marketCapM = Number(row.market_cap_m) || 0;
  if (marketCapM > 0) {
    return marketCapM * 1_000_000;
  }
  const revenuesM = Number(row.revenues_m) || 0;
  return revenuesM > 0 ? revenuesM * 1_000_000 : 0;
}

function toMarketRow(row, quote) {
  const c = Number(quote?.c) || 0;
  const pc = Number(quote?.pc) || 0;
  let dp = Number(quote?.dp) || 0;
  if (!dp && c > 0 && pc > 0) {
    dp = ((c - pc) / pc) * 100;
  }

  return {
    id: String(row.ticker || "").toLowerCase(),
    symbol: String(row.ticker || "").toLowerCase(),
    name: row.company,
    current_price: c || pc || 0,
    price_change_percentage_24h: dp,
    market_cap: marketCapUsd(row),
    market_cap_rank: Number(row.rank) || null,
  };
}

function toGlobalPayload(rows) {
  const totalMarketCap = rows.reduce((sum, row) => sum + marketCapUsd(row), 0);
  const totalVolume = rows.reduce((sum, row) => sum + (Number(row.revenues_m) || 0) * 1_000_000, 0);
  const first = rows[0] ? marketCapUsd(rows[0]) : 0;
  const second = rows[1] ? marketCapUsd(rows[1]) : 0;

  return {
    data: {
      total_market_cap: { usd: totalMarketCap },
      total_volume: { usd: totalVolume },
      market_cap_percentage: {
        btc: totalMarketCap ? (first / totalMarketCap) * 100 : 0,
        eth: totalMarketCap ? (second / totalMarketCap) * 100 : 0,
      },
    },
  };
}

async function buildLiveBootstrap() {
  const rows = await readFortuneRows();
  const top20 = rows.slice(0, 20);

  const markets = [];
  for (const row of top20) {
    let quote = null;
    try {
      quote = await fetchFinnhubQuote(row.ticker);
    } catch {
      quote = null;
    }
    markets.push(toMarketRow(row, quote));
  }

  const trendCandidates = markets
    .slice()
    .sort((a, b) => Math.abs(Number(b.price_change_percentage_24h) || 0) - Math.abs(Number(a.price_change_percentage_24h) || 0))
    .slice(0, 7)
    .map((item) => ({
      item: {
        name: item.name,
        symbol: String(item.symbol || "").toUpperCase(),
        market_cap_rank: item.market_cap_rank,
      },
    }));

  return {
    global: toGlobalPayload(rows),
    trending: { coins: trendCandidates },
    markets,
    meta: {
      source: "vercel-live",
      updated_at_epoch_ms: nowEpochMs(),
    },
  };
}

async function readStaleSnapshot() {
  try {
    const snapshotPath = path.join(process.cwd(), "db.json");
    const raw = await fs.readFile(snapshotPath, "utf8");
    return JSON.parse(raw);
  } catch {
    return null;
  }
}

module.exports = async (_req, res) => {
  res.setHeader("Content-Type", "application/json; charset=utf-8");
  res.setHeader("Cache-Control", "no-store");

  try {
    if (state.bootstrap && nowEpochMs() < state.bootstrapExpiresAt) {
      res.statusCode = 200;
      res.end(JSON.stringify(state.bootstrap));
      return;
    }

    const payload = await buildLiveBootstrap();
    state.bootstrap = payload;
    state.bootstrapExpiresAt = nowEpochMs() + CACHE_TTL_MS;

    res.statusCode = 200;
    res.end(JSON.stringify(payload));
    return;
  } catch {
    const stale = await readStaleSnapshot();
    if (stale) {
      if (!stale.meta || typeof stale.meta !== "object") {
        stale.meta = {};
      }
      stale.meta.source = "vercel-snapshot-fallback";
      res.statusCode = 200;
      res.end(JSON.stringify(stale));
      return;
    }

    res.statusCode = 502;
    res.end(JSON.stringify({ error: "Failed to refresh bootstrap data" }));
  }
};
