# Real-Time Chat Application

See [`realtime-chat/README.md`](./realtime-chat/README.md) for full fresh-clone setup instructions, architecture details, environment configuration, and `goose` migrations.

## Quickstart (Fresh Clone)

```bash
# 1. Start PostgreSQL (creates chat_db and chat_test)
cd realtime-chat
docker compose up -d

# 2. Configure backend environment & set a real 32+ char AUTH_SECRET in backend/.env
cd backend
cp .env.example .env
# Edit .env and replace AUTH_SECRET with output of: openssl rand -hex 32

# 3. Verify & start Go backend (auto-applies goose migrations on empty chat_db)
go vet ./...
go test -race ./...
go run ./cmd/server

# 4. In another terminal, start the React app on http://localhost:5173
cd realtime-chat/web
npm install
npm run dev
```
