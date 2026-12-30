# Real-Time Chat Application

Full-stack real-time chat platform built with **Go 1.26**, **PostgreSQL**, **Redis**, **WebSockets** (`coder/websocket`), and **React 19** — featuring `goose` SQL migrations, post-commit `client_msg_id` acknowledgments, exponential-backoff reconnect with `after_seq` catch-up, cursor pagination, group chats with per-reader receipts, cross-server Redis Pub/Sub, expiring-key online presence, typing indicators, `/metrics` observability, and full Docker Compose + Render HTTPS packaging.

> **Live Demo:** **[https://realtime-chat-r17w.onrender.com/](https://realtime-chat-r17w.onrender.com/)**

[![Deploy to Render](https://render.com/images/deploy-to-render-button.svg)](https://render.com/deploy?repo=https://github.com/cyanid1x/Real-time-chat-application)

See **[`realtime-chat/README.md`](./realtime-chat/README.md)** for full architecture, Render & Docker Compose + Hosted PostgreSQL HTTPS deployment instructions, `/metrics` observability details, and load-test methodology.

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

## Deploy on Render (1-Click Managed PostgreSQL + Automatic HTTPS & WebSockets)

1. Click **[Deploy to Render](https://render.com/deploy?repo=https://github.com/cyanid1x/Real-time-chat-application)** (or open [Render Blueprints](https://dashboard.render.com/blueprints) and connect `cyanid1x/Real-time-chat-application`).
2. Render reads [`render.yaml`](./render.yaml) and [`Dockerfile`](./Dockerfile) to automatically provision a free **PostgreSQL** database, generate a 32+ byte `AUTH_SECRET`, and deploy your public `https://<your-app>.onrender.com` URL (`RENDER_EXTERNAL_URL` is detected automatically for CORS & `wss://` WebSockets).

## Production Deploy on VPS (Hosted PostgreSQL + Automatic Let's Encrypt HTTPS)

```bash
cd realtime-chat
cp .env.prod.example .env.prod
# Set DOMAIN, hosted PostgreSQL DATABASE_URL (?sslmode=require), and AUTH_SECRET
docker compose --env-file .env.prod -f docker-compose.prod.yml up --build -d
```
