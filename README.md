# Real-Time Chat Application

Full-stack real-time chat platform built with **Go 1.26**, **PostgreSQL**, **Redis**, **WebSockets** (`coder/websocket`), and **React 19** — featuring `goose` SQL migrations, post-commit `client_msg_id` acknowledgments, exponential-backoff reconnect with `after_seq` catch-up, cursor pagination, group chats with per-reader receipts, cross-server Redis Pub/Sub, expiring-key online presence, typing indicators, `/metrics` observability, and full Docker Compose + Railway HTTPS packaging.

[![Deploy on Railway](https://railway.com/button.svg)](https://railway.com/new)

See **[`realtime-chat/README.md`](./realtime-chat/README.md)** for full architecture, Railway & Docker Compose + Hosted PostgreSQL HTTPS deployment instructions, `/metrics` observability details, and load-test methodology.

## Measured Load-Test Highlights (2 Load-Balanced Go Servers + Redis + PostgreSQL)

| Workload | Concurrent WS Users | Throughput | End-to-End Cross-Server Delivery (`p50` / `p95` / `p99`) | Errors |
| :--- | :--- | :--- | :--- | :--- |
| **Sustained Interactive (`100ms` pace)** | **100** (`50` / server) | **996.3 msgs/sec** (`1,992.6` WS deliveries/sec) | **1.54 ms** / **2.65 ms** / **5.31 ms** | **0** |
| **Unthrottled Saturation Burst** | **100** (`50` / server) | **1,781.6 msgs/sec** (`3,563.2` WS deliveries/sec) | Server `p50`: **13.8–14.1 ms** | **0** |
| **10,000-Message Chat Open (`limit=50`)** | — | — | **3.59 ms** avg (vs **1.98 ms** for 10-msg chat) | **0** |

## Quickstart (Docker Compose — Full Stack on `http://localhost:8080`)

```bash
cd realtime-chat
docker compose up --build -d
```

## Deploy on Railway (Managed PostgreSQL + Automatic HTTPS & WebSockets)

1. Go to **[Railway](https://railway.com/new)** → **Deploy from GitHub repo** → select `cyanid1x/Real-time-chat-application` (uses root [`Dockerfile`](./Dockerfile) and [`railway.json`](./railway.json) automatically).
2. In the same Railway project, click **+ New → Database → Add PostgreSQL** (and optionally **Add Redis**).
3. On your app service's **Variables** tab, add:
   - `DATABASE_URL` → `${{Postgres.DATABASE_URL}}`
   - `AUTH_SECRET` → any random 32+ character secret (e.g. `openssl rand -hex 32`)
   - *(Optional)* `REDIS_URL` → `${{Redis.REDIS_URL}}`
4. Open **Settings → Networking → Generate Domain** to get your public `https://<your-app>.up.railway.app` URL (`RAILWAY_PUBLIC_DOMAIN` is detected automatically for CORS & `wss://` WebSockets).

## Production Deploy on VPS (Hosted PostgreSQL + Automatic Let's Encrypt HTTPS)

```bash
cd realtime-chat
cp .env.prod.example .env.prod
# Set DOMAIN, hosted PostgreSQL DATABASE_URL (?sslmode=require), and AUTH_SECRET
docker compose --env-file .env.prod -f docker-compose.prod.yml up --build -d
```
