# Fortune 500 Dashboard Golang

A lightweight Fortune 500 stock placement dashboard built with Golang.

## Overview

- Go HTTP server using net/http
- JSON handling with encoding/json
- Server-side Finnhub quote integration
- Fortune 500 ranking dataset (top 500 rows)
- Lightweight static dashboard UI served by the Go app
- Render free-tier deployment via Docker

## Project Structure

- main.go: Go server and API proxy routes
- fortune500.json: Fortune 500 ranked companies (rank, company, ticker)
- static/index.html: Dashboard layout
- static/styles.css: Styling
- static/app.js: Client-side rendering logic
- api/bootstrap-refresh.js: Vercel serverless bootstrap refresh route
- go.mod: Go module config
- Dockerfile: Containerized deploy/runtime
- render.yaml: Render Blueprint

## Local Development

### 1. Configure environment

```bash
cp .env.example .env
```

Optional variables:

- FINNHUB_BASE_URL (default: https://finnhub.io/api/v1)
- FINNHUB_API_KEY (required for live quotes)
- FINNHUB_WEBHOOK_SECRET (optional)
- FORTUNE_DATA_PATH (default: ./fortune500.json)
- PORT (default: 8080)
- FRONTEND_ORIGIN (default: *)
- SNAPSHOT_PATH (default: ./db.json)
- STATIC_DIR (default: ./static)

### 2. Build and run

```bash
go run main.go
```

Open http://localhost:8080

## API Endpoints

- GET /health
- GET /api/global
- GET /api/bootstrap
- GET /api/trending
- GET /api/markets?vs_currency=usd&per_page=20&page=1
- GET /api/history?coin_id=AAPL&days=365&vs_currency=usd

## Repository

- https://github.com/WilliamStaudenmeier/fortune-500-golang
