# Real-Time Chat Application

Full-stack chat application built with **Go**, **PostgreSQL** (`pgx/v5` + `goose` migrations), and **React 19** (Vite).

## Folder Structure

```text
realtime-chat/
  backend/
    cmd/server/main.go   # Server entrypoint, http.Server timeouts, graceful shutdown
    internal/
      config/            # Environment validation (DATABASE_URL, AUTH_SECRET, ALLOWED_ORIGIN)
      auth/              # PBKDF2-HMAC-SHA256 password hashing and signed bearer tokens
      chat/              # Domain rules: registration, membership, direct chats, messaging
      store/             # PostgreSQL queries and goose migration runner
      httpapi/           # HTTP handlers, auth middleware, structured slog logging, strict CORS
      realtime/          # WebSocket hub, client pumps, message envelopes
      pubsub/            # In-memory pub/sub broker (Redis later)
    migrations/          # 00001_init.sql (goose SQL migrations)
  web/                   # React 19 + Vite frontend
  loadtest/              # Load and concurrency benchmarks
  docker-compose.yml     # Local PostgreSQL container (creates chat_db and chat_test)
  README.md
```

## Prerequisites

- **Go** `1.26+`
- **Node.js** `20+` and `npm`
- **PostgreSQL** `15+` — via **Docker Compose** (recommended) or a local PostgreSQL service

## Fresh Clone Quickstart

### 1. Start PostgreSQL (`chat_db` and `chat_test`)

**Option A — Docker Compose (recommended):**
```bash
cd realtime-chat
docker compose up -d
```
This starts PostgreSQL on `localhost:5432` and automatically creates both `chat_db` (app database) and `chat_test` (isolated test database) with credentials matching `backend/.env.example`.

**Option B — Local PostgreSQL service:**
```bash
psql -U postgres -c "CREATE DATABASE chat_db;" -c "CREATE DATABASE chat_test;"
```

### 2. Configure `backend/.env`

Copy `.env.example` to `.env` inside `realtime-chat/backend`:

```bash
cd realtime-chat/backend
cp .env.example .env
```

Generate a real `AUTH_SECRET` (at least 32 characters — the server refuses to start with an empty, short, or placeholder secret) and set it in `backend/.env`:

- **Linux / macOS / Git Bash:**
  ```bash
  openssl rand -hex 32
  ```
- **Windows PowerShell:**
  ```powershell
  -join ((1..32) | ForEach-Object { "{0:x2}" -f (Get-Random -Maximum 256) })
  ```

*(If you used Option B with a local PostgreSQL install instead of Docker, also update the password and port in `DATABASE_URL` and `TEST_DATABASE_URL` inside `backend/.env`.)*

### 3. Start the Go Backend

```bash
cd realtime-chat/backend
go run ./cmd/server
```

On startup against an empty `chat_db`, the server automatically runs embedded `goose` migrations (`migrations/00001_init.sql`) and listens on `http://localhost:8080` (`GET /health` returns `{"database":"connected","status":"ok"}`).

### 4. Start the React Frontend

In a second terminal:

```bash
cd realtime-chat/web
npm install
npm run dev
```

Open `http://localhost:5173` in your browser. The Go backend's strict CORS policy only permits requests from `ALLOWED_ORIGIN` (`http://localhost:5173` by default).

## Running Tests & Static Analysis

Backend static analysis and race-detector tests (runs exclusively against `chat_test`):

```bash
cd realtime-chat/backend
go vet ./...
go test -race -v ./...
```

Frontend lint, unit tests, and production bundle check:

```bash
cd realtime-chat/web
npm run lint
npm test
npm run build
```
