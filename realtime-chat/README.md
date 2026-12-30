# Real-Time Chat Application

Production-grade real-time chat system built with **Go 1.26**, **PostgreSQL** (`pgx/v5` + `goose` migrations), **Redis** (cross-server Pub/Sub + atomic Lua expiring-key online presence), **WebSockets** (`coder/websocket`), and **React 19** (Vite).

[![Deploy on Railway](https://railway.com/button.svg)](https://railway.com/new)

> **Live Demo Link:** *(Deploy on Railway via the steps below or `docker-compose.prod.yml` + Caddy HTTPS, then paste your public `https://<your-app>.up.railway.app` URL here so recruiters can open and try it immediately.)*

---

## Architecture & Folder Structure

```text
realtime-chat/
  backend/
    cmd/
      server/main.go       # Backend server, timeouts, STATIC_DIR SPA host, graceful WS/HTTP shutdown
      lb/main.go           # Local HTTP + WebSocket round-robin load balancer (optional embedded Redis)
      loadtest/main.go     # Concurrent WebSocket load generator & /metrics scraper
    internal/
      config/              # Strict validation (DATABASE_URL, AUTH_SECRET >= 32 chars, ALLOWED_ORIGIN)
      auth/                # PBKDF2-HMAC-SHA256 (210k iterations) + signed bearer tokens
      chat/                # Domain rules: 1:1 & group chats, client_msg_id dedup, seq pagination, receipts
      store/               # All PostgreSQL queries & advisory-locked goose migration runner
      httpapi/             # HTTP handlers, /ws upgrade, /metrics, presence enrichment, strict CORS
      realtime/            # WebSocket hub, per-socket reader/writer pumps, slow-client eviction
      pubsub/              # In-memory & Redis Pub/Sub brokers + atomic Lua expiring-key presence
      metrics/             # Lock-free open_connections, delivery_time_ms histogram/percentiles, error counters
      lb/                  # Round-robin HTTP & WebSocket reverse proxy
    migrations/            # 00001_init.sql, 00002_reliability.sql
    Dockerfile             # Multi-stage Go backend container
  docker/
    nginx/                 # Multi-stage React SPA build + Nginx HTTP/WS load balancer
    caddy/Caddyfile        # Automatic Let's Encrypt / ZeroSSL HTTPS termination
    postgres/              # Initializes chat_db and isolated chat_test databases
  web/                     # React 19 + Vite frontend (exponential reconnect, after_seq catch-up, groups, typing)
  loadtest/                # Reproducible 2-server + Redis + LB benchmark scripts
  Dockerfile               # Full-stack single-container image (React dist + Go server) for PaaS HTTPS deploys
  docker-compose.yml       # Local full-stack cluster (Postgres + Redis + server1 + server2 + Nginx SPA/LB)
  docker-compose.prod.yml  # Production cluster (Hosted PostgreSQL + Redis + server1 + server2 + Nginx + Caddy HTTPS)
  .env.prod.example        # Production env template for hosted PostgreSQL & HTTPS domain
```

---

## Measured Load-Test Benchmarks

Measured on a 20-logical-CPU Windows x86_64 host (`go1.27.5 windows/amd64`, PostgreSQL 19, two backend server processes `server-1` and `server-2` behind the round-robin load balancer, Redis Pub/Sub + expiring-key presence enabled, every message durably committed in a `FOR UPDATE` transaction with `client_msg_id` UUID deduplication before `message.ack` or fan-out).

### 1. Sustained Concurrent Load — 100 Active WebSocket Users Across 2 Servers (`100ms` per-user pace, staggered)

Command:
```powershell
powershell -ExecutionPolicy Bypass -File .\realtime-chat\loadtest\run.ps1 -Users 100 -MessagesPerUser 20 -Pace 100ms
```

| Metric | Measured Value |
| :--- | :--- |
| **Concurrent Open WebSockets** | **100** (`50` on `server-1`, `50` on `server-2`) |
| **Conversations Active** | **50** pairs (cross-server 1:1 chats) |
| **Messages Committed & Acknowledged** | **2,000 / 2,000** (`100%`, **0 lost**) |
| **WebSocket `message.new` Frames Delivered** | **4,000** (`2,000` on `server-1` + `2,000` on `server-2`) |
| **Sustained Throughput** | **996.3 committed msgs/sec** (**1,992.6 WS deliveries/sec**) |
| **Client Post-Commit ACK Latency (`message.send -> message.ack`)** | **p50: 1.10 ms** · **avg: 1.63 ms** · **p95: 2.61 ms** · **p99: 5.03 ms** |
| **Client Cross-Server E2E Delivery (`sender -> partner message.new`)** | **p50: 1.54 ms** · **avg: 1.78 ms** · **p95: 2.65 ms** · **p99: 5.31 ms** |
| **Server-Recorded Delivery Time (`server-1` `/metrics`)** | **p50: 1.21 ms** · **p95: 2.62 ms** · **p99: 4.96 ms** |
| **Server-Recorded Delivery Time (`server-2` `/metrics`)** | **p50: 1.26 ms** · **p95: 2.65 ms** · **p99: 7.25 ms** |
| **Errors (`client_errors` / `server-1` / `server-2` `errors_total`)** | **0 / 0 / 0** |

### 2. Unthrottled Peak Saturation Burst — 100 Users, Zero Delay (`-Pace 0s`)

| Metric | Measured Value |
| :--- | :--- |
| **Messages Committed in 1.123 s** | **2,000 / 2,000** (**1,781.6 committed msgs/sec**) |
| **WebSocket Frame Fan-Out Rate** | **3,563.2 `message.new` deliveries/sec** |
| **Server-Recorded Delivery Time (`p50` / `p95`)** | **13.79 ms – 14.10 ms (p50)** · **103.77 ms – 107.41 ms (p95)** |
| **Total Errors (`client` + `server-1` + `server-2`)** | **0** |

### 3. History Pagination Open Latency (`?before=<seq>&limit=50` /Newest-50 Open)

| Chat Size | Average Open Latency (`-race` enabled) | PostgreSQL Query Plan |
| :--- | :--- | :--- |
| **10 messages** | **1.98 ms** | B-tree Index Scan on `(conversation_id, seq)` |
| **10,000 messages** | **3.59 ms** | B-tree Index Scan (`ORDER BY seq DESC LIMIT 51`) |

---

## Observability (`GET /metrics` & `GET /health`)

Each backend server records live operational metrics in `internal/metrics`:
- **Open Connections:** `chat_open_connections` (live gauge), `chat_peak_open_connections`, `chat_connections_opened_total`
- **Delivery Time:** `chat_message_delivery_duration_ms` (Prometheus histogram buckets `1ms..1000ms` + JSON `min_ms`, `avg_ms`, `p50_ms`, `p95_ms`, `p99_ms`, `max_ms`, measured end-to-end from inbound message receipt through PostgreSQL `COMMIT`, Redis Pub/Sub hop, Hub queue, and recipient WebSocket `conn.Write`)
- **Errors:** `chat_errors_total{kind="db|http_5xx|presence|pubsub|ws_auth|ws_eviction|ws_frame|ws_upgrade|ws_write"}` and `chat_http_requests_total{status_class="2xx|4xx|5xx"}`

Inspect live metrics:
- **Prometheus exposition format:** `curl http://localhost:8080/metrics`
- **Structured JSON snapshot:** `curl "http://localhost:8080/metrics?format=json"`

---

## Packaging & Running Locally

### Option 1 — Full-Stack Docker Compose (One Command)

Packages and starts **PostgreSQL 17**, **Redis 7**, **two Go backend servers** (`server1` & `server2`), and **Nginx** (serving the production React 19 SPA and load-balancing HTTP + `/ws` WebSockets):

```bash
cd realtime-chat
docker compose up --build -d
```

Open **`http://localhost:8080`** in two browser windows to register two users and chat across the load-balanced servers.

### Option 2 — Local Multi-Process Cluster (No Docker Required)

1. Configure `realtime-chat/backend/.env` (`cp .env.example .env`) with a 32+ character `AUTH_SECRET` (`openssl rand -hex 32`) and your local `DATABASE_URL` / `TEST_DATABASE_URL`.
2. Start the Go load balancer (`:8080`) + embedded Redis (`:6379`):
   ```bash
   cd realtime-chat/backend
   go run ./cmd/lb -addr :8080 -backends http://127.0.0.1:8081,http://127.0.0.1:8082 -embedded-redis 127.0.0.1:6379
   ```
3. Start `server-1` (`:8081`) and `server-2` (`:8082`):
   ```bash
   PORT=8081 INSTANCE_ID=server-1 REDIS_URL=redis://127.0.0.1:6379/0 go run ./cmd/server
   PORT=8082 INSTANCE_ID=server-2 REDIS_URL=redis://127.0.0.1:6379/0 go run ./cmd/server
   ```
4. Start the React dev server (`http://localhost:5173`):
   ```bash
   cd realtime-chat/web
   npm install
   npm run dev
   ```

---

## Deploying to Production (Hosted PostgreSQL + HTTPS)

### Path A — VPS / Cloud VM with Docker Compose + Hosted PostgreSQL + Automatic Caddy HTTPS

1. Create a free hosted PostgreSQL database on **Neon**, **Supabase**, **Render**, or **AWS RDS**, and copy its TLS connection string (`postgres://...?sslmode=require`).
2. Point your domain's DNS `A` record (e.g. `chat.yourdomain.com`) at your VM's public IP with ports `80` and `443` open.
3. On the VM:
   ```bash
   cd realtime-chat
   cp .env.prod.example .env.prod
   # Edit .env.prod:
   #   DOMAIN=chat.yourdomain.com
   #   DATABASE_URL=postgres://user:pass@ep-xyz.neon.tech/chat_db?sslmode=require
   #   AUTH_SECRET=<output of: openssl rand -hex 32>

   docker compose --env-file .env.prod -f docker-compose.prod.yml up --build -d
   ```
   - `server1` and `server2` connect to your hosted PostgreSQL over TLS (`sslmode=require`), acquire the PostgreSQL advisory lock, and apply `goose` migrations automatically on first boot.
   - **Caddy** automatically provisions and renews a **Let's Encrypt HTTPS** certificate for `https://chat.yourdomain.com`, enables `wss://` WebSockets, and proxies through the Nginx load balancer across `server1` and `server2`.

### Path B — Cloud HTTPS Deploy on Railway (Managed PostgreSQL + Optional Redis)

1. Push this repository to GitHub (`main`).
2. Open **[Railway](https://railway.com/new)** → **Deploy from GitHub repo** and select `cyanid1x/Real-time-chat-application` (auto-detected via root [`Dockerfile`](../Dockerfile) and [`railway.json`](../railway.json)).
3. In the Railway project canvas, click **+ New → Database → Add PostgreSQL** (and optionally **Add Redis** for multi-replica Pub/Sub; single-instance deploys fall back to in-memory Pub/Sub automatically when `REDIS_URL` is omitted).
4. On your app service's **Variables** tab, configure:
   - `DATABASE_URL` = `${{Postgres.DATABASE_URL}}` *(or an external Neon/Supabase `postgres://...?sslmode=require` URL)*
   - `AUTH_SECRET` = `<output of: openssl rand -hex 32>` *(must be 32+ characters)*
   - `REDIS_URL` = `${{Redis.REDIS_URL}}` *(optional)*
5. Under **Settings → Networking**, click **Generate Domain** to get a public **`https://<your-app>.up.railway.app`** URL with automatic TLS and `wss://` WebSocket support (`ALLOWED_ORIGIN` auto-locks to `https://${RAILWAY_PUBLIC_DOMAIN}`).

---

## Running Tests & Static Analysis

```bash
# Backend (runs exclusively against isolated chat_test database)
cd realtime-chat/backend
go vet ./...
go test -race -count=1 -v ./...

# Frontend
cd realtime-chat/web
npm run lint
npm test
npm run build
```
