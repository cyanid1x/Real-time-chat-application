FROM golang:1.26-alpine AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -o /out/chat-server ./cmd/server

FROM alpine:3.21
RUN apk add --no-cache ca-certificates wget
COPY --from=build /out/chat-server /usr/local/bin/chat-server
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/chat-server"]
