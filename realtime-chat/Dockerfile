# Full-stack single-image Dockerfile (React 19 static build + Go 1.26 backend)
# Ideal for 1-click HTTPS PaaS deployments (Render, Fly.io, Railway, Koyeb) backed
# by hosted PostgreSQL (Neon / Supabase / Render Postgres) and optional Redis.
FROM node:22-alpine AS web-build
WORKDIR /web

COPY web/package.json web/package-lock.json ./
RUN npm ci

COPY web/ ./
RUN npm run build

FROM golang:1.26-alpine AS go-build
WORKDIR /src

COPY backend/go.mod backend/go.sum ./
RUN go mod download

COPY backend/ ./
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -o /out/chat-server ./cmd/server

FROM alpine:3.21
RUN apk add --no-cache ca-certificates wget
COPY --from=go-build /out/chat-server /usr/local/bin/chat-server
COPY --from=web-build /web/dist /srv/web

ENV PORT=8080
ENV STATIC_DIR=/srv/web
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/chat-server"]
