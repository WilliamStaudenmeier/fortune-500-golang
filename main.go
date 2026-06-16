package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type cacheEntry struct {
	payload   any
	expiresAt time.Time
}

type quoteCacheEntry struct {
	quote     finnhubQuote
	expiresAt time.Time
}

type fortuneCompany struct {
	Rank       int     `json:"rank"`
	Company    string  `json:"company"`
	Ticker     string  `json:"ticker"`
	MarketCapM float64 `json:"market_cap_m"`
	RevenuesM  float64 `json:"revenues_m"`
}

type finnhubQuote struct {
	Current       float64 `json:"c"`
	Change        float64 `json:"d"`
	PercentChange float64 `json:"dp"`
	PreviousClose float64 `json:"pc"`
}

type appState struct {
	client         *http.Client
	finnhubBase    string
	finnhubKey     string
	snapshotPath   string
	staticDir      string
	frontendOrigin string
	fortunePath    string

	cacheMu sync.Mutex
	cache   map[string]cacheEntry

	quoteMu    sync.Mutex
	quoteCache map[string]quoteCacheEntry

	fortuneMu      sync.Mutex
	fortuneData    []fortuneCompany
	fortuneExpires time.Time

	snapshotMu sync.Mutex
}

func main() {
	state := &appState{
		client:         &http.Client{Timeout: 20 * time.Second},
		finnhubBase:    strings.TrimRight(getEnv("FINNHUB_BASE_URL", "https://finnhub.io/api/v1"), "/"),
		finnhubKey:     getEnv("FINNHUB_API_KEY", ""),
		snapshotPath:   getEnv("SNAPSHOT_PATH", "./db.json"),
		staticDir:      getEnv("STATIC_DIR", "./static"),
		frontendOrigin: getEnv("FRONTEND_ORIGIN", "*"),
		fortunePath:    getEnv("FORTUNE_DATA_PATH", "./fortune500.json"),
		cache:          map[string]cacheEntry{},
		quoteCache:     map[string]quoteCacheEntry{},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", state.handleHealth)
	mux.HandleFunc("/api/global", state.handleGlobal)
	mux.HandleFunc("/api/trending", state.handleTrending)
	mux.HandleFunc("/api/markets", state.handleMarkets)
	mux.HandleFunc("/api/history", state.handleHistory)
	mux.HandleFunc("/api/bootstrap", state.handleBootstrap)
	mux.Handle("/", state.handleStatic())

	handler := state.withCORS(mux)

	port := getEnv("PORT", "8080")
	addr := ":" + port
	log.Printf("Fortune 500 Dashboard Golang listening on port %s", port)
	if err := http.ListenAndServe(addr, handler); err != nil {
		log.Fatal(err)
	}
}

func getEnv(key, fallback string) string {
	value := os.Getenv(key)
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func (s *appState) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := s.frontendOrigin
		if origin == "" {
			origin = "*"
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *appState) writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *appState) writeNoCacheJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, status, payload)
}

func (s *appState) handleHealth(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *appState) loadFortune500() ([]fortuneCompany, error) {
	s.fortuneMu.Lock()
	defer s.fortuneMu.Unlock()

	if len(s.fortuneData) > 0 && time.Now().Before(s.fortuneExpires) {
		copyData := make([]fortuneCompany, len(s.fortuneData))
		copy(copyData, s.fortuneData)
		return copyData, nil
	}

	bytes, err := os.ReadFile(s.fortunePath)
	if err != nil {
		return nil, err
	}

	var rows []fortuneCompany
	if err := json.Unmarshal(bytes, &rows); err != nil {
		return nil, err
	}

	filtered := make([]fortuneCompany, 0, len(rows))
	for _, row := range rows {
		if row.Rank <= 0 || row.Rank > 500 || strings.TrimSpace(row.Ticker) == "" {
			continue
		}
		row.Ticker = strings.ToUpper(strings.TrimSpace(row.Ticker))
		filtered = append(filtered, row)
	}

	sort.Slice(filtered, func(i, j int) bool { return filtered[i].Rank < filtered[j].Rank })
	s.fortuneData = filtered
	s.fortuneExpires = time.Now().Add(6 * time.Hour)

	copyData := make([]fortuneCompany, len(filtered))
	copy(copyData, filtered)
	return copyData, nil
}

func (s *appState) fetchFinnhubQuote(symbol string) (finnhubQuote, error) {
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	if symbol == "" {
		return finnhubQuote{}, fmt.Errorf("symbol is required")
	}

	s.quoteMu.Lock()
	if cached, ok := s.quoteCache[symbol]; ok && time.Now().Before(cached.expiresAt) {
		s.quoteMu.Unlock()
		return cached.quote, nil
	}
	s.quoteMu.Unlock()

	if s.finnhubKey == "" {
		return finnhubQuote{}, fmt.Errorf("FINNHUB_API_KEY is not configured")
	}

	url := fmt.Sprintf("%s/quote?symbol=%s&token=%s", s.finnhubBase, symbol, s.finnhubKey)
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return finnhubQuote{}, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := s.client.Do(req)
	if err != nil {
		return finnhubQuote{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return finnhubQuote{}, fmt.Errorf("finnhub request failed %d: %s", resp.StatusCode, string(body))
	}

	var quote finnhubQuote
	if err := json.NewDecoder(resp.Body).Decode(&quote); err != nil {
		return finnhubQuote{}, err
	}

	s.quoteMu.Lock()
	s.quoteCache[symbol] = quoteCacheEntry{quote: quote, expiresAt: time.Now().Add(2 * time.Minute)}
	s.quoteMu.Unlock()

	return quote, nil
}

func marketCapUSD(company fortuneCompany) float64 {
	if company.MarketCapM > 0 {
		return company.MarketCapM * 1_000_000
	}
	if company.RevenuesM > 0 {
		return company.RevenuesM * 1_000_000
	}
	return 0
}

func quoteToMarketRow(company fortuneCompany, quote finnhubQuote) map[string]any {
	price := quote.Current
	if price <= 0 {
		price = quote.PreviousClose
	}
	if price <= 0 {
		price = 0
	}

	pct := quote.PercentChange
	if pct == 0 && quote.PreviousClose > 0 && quote.Current > 0 {
		pct = ((quote.Current - quote.PreviousClose) / quote.PreviousClose) * 100
	}

	return map[string]any{
		"id":                          strings.ToLower(company.Ticker),
		"symbol":                      strings.ToLower(company.Ticker),
		"name":                        company.Company,
		"current_price":               price,
		"price_change_percentage_24h": pct,
		"market_cap":                  marketCapUSD(company),
		"market_cap_rank":             company.Rank,
	}
}

func (s *appState) getMarketsPage(page, perPage int) ([]map[string]any, []fortuneCompany, error) {
	rows, err := s.loadFortune500()
	if err != nil {
		return nil, nil, err
	}

	if perPage <= 0 {
		perPage = 20
	}
	if page <= 0 {
		page = 1
	}

	start := (page - 1) * perPage
	if start >= len(rows) {
		return []map[string]any{}, []fortuneCompany{}, nil
	}
	end := start + perPage
	if end > len(rows) {
		end = len(rows)
	}

	slice := rows[start:end]
	markets := make([]map[string]any, 0, len(slice))
	for _, company := range slice {
		quote, err := s.fetchFinnhubQuote(company.Ticker)
		if err != nil {
			quote = finnhubQuote{}
		}
		markets = append(markets, quoteToMarketRow(company, quote))
	}
	return markets, slice, nil
}

func (s *appState) buildGlobalPayload() (map[string]any, error) {
	rows, err := s.loadFortune500()
	if err != nil {
		return nil, err
	}

	totalCap := 0.0
	totalRevenue := 0.0
	for _, company := range rows {
		totalCap += marketCapUSD(company)
		if company.RevenuesM > 0 {
			totalRevenue += company.RevenuesM * 1_000_000
		}
	}

	var firstCap, secondCap float64
	if len(rows) > 0 {
		firstCap = marketCapUSD(rows[0])
	}
	if len(rows) > 1 {
		secondCap = marketCapUSD(rows[1])
	}
	domA := 0.0
	domB := 0.0
	if totalCap > 0 {
		domA = (firstCap / totalCap) * 100
		domB = (secondCap / totalCap) * 100
	}

	return map[string]any{
		"data": map[string]any{
			"total_market_cap": map[string]any{"usd": totalCap},
			"total_volume":     map[string]any{"usd": totalRevenue},
			"market_cap_percentage": map[string]any{
				"btc": domA,
				"eth": domB,
			},
		},
	}, nil
}

func (s *appState) buildTrendingPayload() (map[string]any, error) {
	rows, err := s.loadFortune500()
	if err != nil {
		return nil, err
	}

	limit := 50
	if limit > len(rows) {
		limit = len(rows)
	}
	type trendItem struct {
		Company fortuneCompany
		Pct     float64
	}
	items := make([]trendItem, 0, limit)
	for _, company := range rows[:limit] {
		quote, err := s.fetchFinnhubQuote(company.Ticker)
		if err != nil {
			continue
		}
		items = append(items, trendItem{Company: company, Pct: quote.PercentChange})
	}

	sort.Slice(items, func(i, j int) bool {
		ai := items[i].Pct
		if ai < 0 {
			ai = -ai
		}
		aj := items[j].Pct
		if aj < 0 {
			aj = -aj
		}
		return ai > aj
	})

	if len(items) > 7 {
		items = items[:7]
	}

	coins := make([]map[string]any, 0, len(items))
	for _, item := range items {
		coins = append(coins, map[string]any{
			"item": map[string]any{
				"name":            item.Company.Company,
				"symbol":          item.Company.Ticker,
				"market_cap_rank": item.Company.Rank,
			},
		})
	}

	return map[string]any{"coins": coins}, nil
}

func (s *appState) handleGlobal(w http.ResponseWriter, _ *http.Request) {
	payload, err := s.buildGlobalPayload()
	if err != nil {
		s.writeJSON(w, http.StatusBadGateway, map[string]any{"error": "Failed to fetch global market data"})
		return
	}
	s.writeJSON(w, http.StatusOK, payload)
}

func (s *appState) handleTrending(w http.ResponseWriter, _ *http.Request) {
	payload, err := s.buildTrendingPayload()
	if err != nil {
		s.writeJSON(w, http.StatusBadGateway, map[string]any{"error": "Failed to fetch trending data"})
		return
	}
	s.writeJSON(w, http.StatusOK, payload)
}

func (s *appState) handleMarkets(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page := 1
	if parsed, err := strconv.Atoi(strings.TrimSpace(q.Get("page"))); err == nil && parsed > 0 {
		page = parsed
	}
	perPage := 20
	if parsed, err := strconv.Atoi(strings.TrimSpace(q.Get("per_page"))); err == nil && parsed > 0 {
		perPage = parsed
	}

	payload, _, err := s.getMarketsPage(page, perPage)
	if err != nil {
		s.writeJSON(w, http.StatusBadGateway, map[string]any{"error": "Failed to fetch market list"})
		return
	}
	s.writeJSON(w, http.StatusOK, payload)
}

func (s *appState) handleHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ticker := strings.ToUpper(strings.TrimSpace(q.Get("coin_id")))
	if ticker == "" {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "coin_id is required"})
		return
	}
	if s.finnhubKey == "" {
		s.writeJSON(w, http.StatusBadGateway, map[string]any{"error": "FINNHUB_API_KEY is not configured"})
		return
	}

	days := 365
	if parsed, err := strconv.Atoi(strings.TrimSpace(q.Get("days"))); err == nil && parsed > 0 {
		days = parsed
	}
	to := time.Now().Unix()
	from := time.Now().Add(-time.Duration(days) * 24 * time.Hour).Unix()
	url := fmt.Sprintf("%s/stock/candle?symbol=%s&resolution=D&from=%d&to=%d&token=%s", s.finnhubBase, ticker, from, to, s.finnhubKey)

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		s.writeJSON(w, http.StatusBadGateway, map[string]any{"error": "Failed to fetch market history"})
		return
	}
	req.Header.Set("Accept", "application/json")

	resp, err := s.client.Do(req)
	if err != nil {
		s.writeJSON(w, http.StatusBadGateway, map[string]any{"error": "Failed to fetch market history"})
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		s.writeJSON(w, http.StatusBadGateway, map[string]any{"error": "Failed to fetch market history"})
		return
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		s.writeJSON(w, http.StatusBadGateway, map[string]any{"error": "Failed to fetch market history"})
		return
	}

	status, _ := payload["s"].(string)
	if status != "ok" {
		s.writeJSON(w, http.StatusBadGateway, map[string]any{"error": "Failed to fetch market history"})
		return
	}

	closes, _ := payload["c"].([]any)
	times, _ := payload["t"].([]any)
	prices := make([][]any, 0, len(closes))
	for i := 0; i < len(closes) && i < len(times); i++ {
		ts, okTs := times[i].(float64)
		closeVal, okClose := closes[i].(float64)
		if !okTs || !okClose {
			continue
		}
		prices = append(prices, []any{int64(ts * 1000), closeVal})
	}

	s.writeJSON(w, http.StatusOK, map[string]any{"prices": prices})
}

func isCompleteBootstrap(payload map[string]any) bool {
	_, hasGlobal := payload["global"]
	_, hasTrending := payload["trending"]
	_, hasMarkets := payload["markets"]
	return hasGlobal && hasTrending && hasMarkets
}

func (s *appState) fetchLiveBootstrap() (map[string]any, error) {
	global, err := s.buildGlobalPayload()
	if err != nil {
		return nil, err
	}
	trending, err := s.buildTrendingPayload()
	if err != nil {
		return nil, err
	}
	markets, _, err := s.getMarketsPage(1, 20)
	if err != nil {
		return nil, err
	}

	return map[string]any{
		"global":   global,
		"trending": trending,
		"markets":  markets,
		"meta": map[string]any{
			"source":              "live",
			"updated_at_epoch_ms": time.Now().UnixMilli(),
		},
	}, nil
}

func (s *appState) readSnapshot() (map[string]any, bool) {
	s.snapshotMu.Lock()
	defer s.snapshotMu.Unlock()
	bytes, err := os.ReadFile(s.snapshotPath)
	if err != nil {
		return nil, false
	}
	var payload map[string]any
	if err := json.Unmarshal(bytes, &payload); err != nil {
		return nil, false
	}
	if !isCompleteBootstrap(payload) {
		return nil, false
	}
	return payload, true
}

func (s *appState) writeSnapshot(payload map[string]any) {
	s.snapshotMu.Lock()
	defer s.snapshotMu.Unlock()

	if err := os.MkdirAll(filepath.Dir(s.snapshotPath), 0o755); err != nil {
		return
	}

	bytes, err := json.Marshal(payload)
	if err != nil {
		return
	}
	tmpPath := s.snapshotPath + ".tmp"
	if err := os.WriteFile(tmpPath, bytes, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmpPath, s.snapshotPath)
}

func asMap(value any) map[string]any {
	out, ok := value.(map[string]any)
	if !ok || out == nil {
		return map[string]any{}
	}
	return out
}

func (s *appState) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	forceRefresh := false
	if raw := strings.TrimSpace(r.URL.Query().Get("refresh")); raw != "" {
		parsed, _ := strconv.ParseBool(raw)
		forceRefresh = parsed || raw == "1"
	}

	if !forceRefresh {
		if snapshot, ok := s.readSnapshot(); ok {
			meta := asMap(snapshot["meta"])
			meta["source"] = "snapshot"
			meta["served_at_epoch_ms"] = time.Now().UnixMilli()
			snapshot["meta"] = meta
			s.writeNoCacheJSON(w, http.StatusOK, snapshot)
			return
		}
	}

	live, err := s.fetchLiveBootstrap()
	if err == nil {
		s.writeSnapshot(live)
		s.writeNoCacheJSON(w, http.StatusOK, live)
		return
	}

	if snapshot, ok := s.readSnapshot(); ok {
		meta := asMap(snapshot["meta"])
		meta["source"] = "snapshot-fallback"
		meta["served_at_epoch_ms"] = time.Now().UnixMilli()
		meta["warning"] = "live-refresh-failed"
		snapshot["meta"] = meta
		s.writeNoCacheJSON(w, http.StatusOK, snapshot)
		return
	}

	s.writeNoCacheJSON(w, http.StatusBadGateway, map[string]any{"error": "Failed to fetch bootstrap data"})
}

func (s *appState) handleStatic() http.Handler {
	fileServer := http.FileServer(http.Dir(s.staticDir))
	indexPath := filepath.Join(s.staticDir, "index.html")

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/health" {
			http.NotFound(w, r)
			return
		}

		candidate := filepath.Join(s.staticDir, filepath.Clean(r.URL.Path))
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			fileServer.ServeHTTP(w, r)
			return
		}

		http.ServeFile(w, r, indexPath)
	})
}
