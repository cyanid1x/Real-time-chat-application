# Load Testing Suite

Runs end-to-end concurrent WebSocket load tests against a single server, a multi-server load-balanced cluster, or a deployed HTTPS URL (`wss://`).

## What It Measures

1. **Concurrent WebSocket Connections (`open_connections`):** Connects `N` authenticated users simultaneously through the load balancer, verifying balanced socket distribution across `server-1` and `server-2` and scraping `/metrics?format=json`.
2. **Post-Commit ACK Latency (`client_ack_latency_ms`):** Client-measured round-trip from `message.send` over WebSocket -> PostgreSQL `FOR UPDATE` seq allocation + `COMMIT` -> `message.ack` (`min`, `avg`, `p50`, `p95`, `p99`, `max`).
3. **Cross-Server End-to-End Delivery Latency (`client_e2e_delivery_ms` & server `delivery_time_ms`):** Time from sender `message.send` on one server -> PostgreSQL commit -> Redis Pub/Sub -> recipient `message.new` receipt on the partner's WebSocket.
4. **Error Rate (`client_errors` & server `errors_total`):** Verifies zero dropped frames, zero 5xx responses, and zero WebSocket protocol/transport errors under sustained concurrency.

## Running the Load Test

Against a running cluster on `http://127.0.0.1:8080`:

```bash
cd realtime-chat/backend
go run ./cmd/loadtest \
  -url http://127.0.0.1:8080 \
  -origin http://localhost:5173 \
  -users 100 \
  -messages-per-user 20 \
  -upstreams http://127.0.0.1:8081,http://127.0.0.1:8082
```

Or run the self-contained 2-server + Redis + Load Balancer benchmark on Windows PowerShell (uses `chat_test` and cleans up all test rows afterward):

```powershell
powershell -ExecutionPolicy Bypass -File .\realtime-chat\loadtest\run.ps1
```
