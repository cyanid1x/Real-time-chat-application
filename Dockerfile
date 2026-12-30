# Root full-stack single-image Dockerfile (React 19 static build + Go 1.26 backend)
# Used by Render (render.yaml) and other container hosts from the repository root.
FROM node:22-alpine AS web-build
WORKDIR /web

COPY realtime-chat/web/package.json realtime-chat/web/package-lock.json ./
RUN npm ci

COPY realtime-chat/web/ ./
RUN npm run build

FROM golang:1.26-alpine AS go-build
WORKDIR /src

COPY realtime-chat/backend/go.mod realtime-chat/backend/go.sum ./
RUN go mod download

COPY realtime-chat/backend/ ./
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -o /out/chat-server ./cmd/server

FROM alpine:3.21
RUN apk add --no-cache ca-certificates wget
COPY --from=go-build /out/chat-server /usr/local/bin/chat-server
COPY --from=web-build /web/dist /srv/web

ENV PORT=8080
ENV STATIC_DIR=/srv/web
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/chat-server"]
