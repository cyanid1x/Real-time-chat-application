package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"realtime-chat/backend/internal/chat"
	"realtime-chat/backend/internal/config"
	"realtime-chat/backend/internal/metrics"
	"realtime-chat/backend/internal/realtime"
	"realtime-chat/backend/internal/store"
)

type simUser struct {
	index        int
	id           int64
	username     string
	token        string
	convID       int64
	instanceID   string
	ws           *websocket.Conn
	ackReceived  atomic.Int64
	newsReceived atomic.Int64
}

type summaryStats struct {
	Count int     `json:"count"`
	MinMs float64 `json:"min_ms"`
	AvgMs float64 `json:"avg_ms"`
	P50Ms float64 `json:"p50_ms"`
	P95Ms float64 `json:"p95_ms"`
	P99Ms float64 `json:"p99_ms"`
	MaxMs float64 `json:"max_ms"`
}

type loadReport struct {
	TargetURL              string             `json:"target_url"`
	Users                  int                `json:"users"`
	Conversations          int                `json:"conversations"`
	MessagesSent           int                `json:"messages_sent"`
	AcksReceived           int64              `json:"acks_received"`
	RecipientDeliveries    int64              `json:"recipient_deliveries"`
	DurationSeconds        float64            `json:"duration_seconds"`
	MessagesPerSec         float64            `json:"messages_per_sec"`
	DeliveriesPerSec       float64            `json:"deliveries_per_sec"`
	ClientErrors           int64              `json:"client_errors"`
	InstanceDistribution   map[string]int     `json:"instance_distribution"`
	ClientAckLatency       summaryStats       `json:"client_ack_latency_ms"`
	ClientEndToEndDelivery summaryStats       `json:"client_e2e_delivery_ms"`
	ServerMetrics          []metrics.Snapshot `json:"server_metrics"`
}

func computeStats(durations []time.Duration) summaryStats {
	if len(durations) == 0 {
		return summaryStats{}
	}
	ms := make([]float64, len(durations))
	var sum float64
	for i, d := range durations {
		v := float64(d.Microseconds()) / 1000.0
		ms[i] = v
		sum += v
	}
	slices.Sort(ms)
	pct := func(p float64) float64 {
		idx := int(math.Ceil(p*float64(len(ms)))) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(ms) {
			idx = len(ms) - 1
		}
		return math.Round(ms[idx]*100) / 100
	}
	return summaryStats{
		Count: len(ms),
		MinMs: math.Round(ms[0]*100) / 100,
		AvgMs: math.Round((sum/float64(len(ms)))*100) / 100,
		P50Ms: pct(0.50),
		P95Ms: pct(0.95),
		P99Ms: pct(0.99),
		MaxMs: math.Round(ms[len(ms)-1]*100) / 100,
	}
}

func main() {
	baseURL := flag.String("url", "http://127.0.0.1:8080", "Target HTTP(S) base URL (server or load balancer)")
	origin := flag.String("origin", "http://localhost:5173", "Origin header sent on WebSocket upgrade")
	numUsers := flag.Int("users", 100, "Concurrent WebSocket users (must be an even integer >= 2)")
	msgsPerUser := flag.Int("messages-per-user", 20, "Messages sent by each connected user")
	pace := flag.Duration("pace", 0, "Optional delay between consecutive messages from the same user (e.g. 20ms)")
	upstreamsRaw := flag.String("upstreams", "", "Optional comma-separated backend URLs to scrape /metrics?format=json directly")
	prefixFlag := flag.String("prefix", "", "Optional username prefix for created test accounts")
	jsonOut := flag.String("json-out", "", "Optional file path to write JSON benchmark report")
	cleanupTestDB := flag.Bool("cleanup-test-db", false, "Delete load-test rows matching prefix from TEST_DATABASE_URL after completion")
	flag.Parse()

	if *numUsers < 2 || *numUsers%2 != 0 {
		fmt.Fprintln(os.Stderr, "-users must be an even integer >= 2")
		os.Exit(1)
	}
	if *msgsPerUser < 1 {
		fmt.Fprintln(os.Stderr, "-messages-per-user must be >= 1")
		os.Exit(1)
	}

	target := strings.TrimRight(strings.TrimSpace(*baseURL), "/")
	httpClient := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        256,
			MaxIdleConnsPerHost: 256,
		},
	}

	runPrefix := strings.TrimSpace(*prefixFlag)
	if runPrefix == "" {
		runPrefix = fmt.Sprintf("lt_%d_", time.Now().Unix()%1000000)
	}

	fmt.Printf("==> Load test target: %s (%d concurrent users, %d msgs/user = %d committed messages)\n",
		target, *numUsers, *msgsPerUser, (*numUsers)*(*msgsPerUser))

	users := make([]*simUser, *numUsers)
	const password = "loadTestPassword123!"

	// 1. Register & login all simulated users with bounded concurrency (PBKDF2 is CPU-intensive by design).
	regSem := make(chan struct{}, 16)
	var regWg sync.WaitGroup
	var setupErr atomic.Value

	for i := range *numUsers {
		regWg.Add(1)
		go func(idx int) {
			defer regWg.Done()
			regSem <- struct{}{}
			defer func() { <-regSem }()

			uname := fmt.Sprintf("%su%03d", runPrefix, idx)
			body := fmt.Sprintf(`{"username":%q,"password":%q}`, uname, password)

			regReq, _ := http.NewRequest(http.MethodPost, target+"/register", bytes.NewBufferString(body))
			regReq.Header.Set("Content-Type", "application/json")
			regResp, err := httpClient.Do(regReq)
			if err != nil {
				setupErr.Store(fmt.Errorf("register %s: %w", uname, err))
				return
			}
			_, _ = io.Copy(io.Discard, regResp.Body)
			_ = regResp.Body.Close()
			if regResp.StatusCode != http.StatusCreated && regResp.StatusCode != http.StatusConflict {
				setupErr.Store(fmt.Errorf("register %s unexpected status %d", uname, regResp.StatusCode))
				return
			}

			loginReq, _ := http.NewRequest(http.MethodPost, target+"/login", bytes.NewBufferString(body))
			loginReq.Header.Set("Content-Type", "application/json")
			loginResp, err := httpClient.Do(loginReq)
			if err != nil {
				setupErr.Store(fmt.Errorf("login %s: %w", uname, err))
				return
			}
			defer loginResp.Body.Close()
			if loginResp.StatusCode != http.StatusOK {
				raw, _ := io.ReadAll(loginResp.Body)
				setupErr.Store(fmt.Errorf("login %s status %d: %s", uname, loginResp.StatusCode, string(raw)))
				return
			}
			var lr struct {
				Token string    `json:"token"`
				User  chat.User `json:"user"`
			}
			if err := json.NewDecoder(loginResp.Body).Decode(&lr); err != nil {
				setupErr.Store(fmt.Errorf("decode login %s: %w", uname, err))
				return
			}
			users[idx] = &simUser{
				index:    idx,
				id:       lr.User.ID,
				username: lr.User.Username,
				token:    lr.Token,
			}
		}(i)
	}
	regWg.Wait()
	if errVal := setupErr.Load(); errVal != nil {
		fmt.Fprintf(os.Stderr, "user setup failed: %v\n", errVal)
		os.Exit(1)
	}

	// 2. Pair users (0,1), (2,3), ... into 1:1 conversations.
	numPairs := *numUsers / 2
	for p := range numPairs {
		uA := users[2*p]
		uB := users[2*p+1]
		reqBody := fmt.Sprintf(`{"target_user_id":%d}`, uB.id)
		req, _ := http.NewRequest(http.MethodPost, target+"/conversations", bytes.NewBufferString(reqBody))
		req.Header.Set("Authorization", "Bearer "+uA.token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpClient.Do(req)
		if err != nil {
			fmt.Fprintf(os.Stderr, "create conversation pair %d failed: %v\n", p, err)
			os.Exit(1)
		}
		var out struct {
			Conversation chat.Conversation `json:"conversation"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		_ = resp.Body.Close()
		if out.Conversation.ID <= 0 {
			fmt.Fprintf(os.Stderr, "invalid conversation ID for pair %d\n", p)
			os.Exit(1)
		}
		uA.convID = out.Conversation.ID
		uB.convID = out.Conversation.ID
	}

	// 3. Connect all WebSockets simultaneously through the target / load balancer.
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	wsURL := "ws" + strings.TrimPrefix(target, "http") + "/ws"
	instanceDist := make(map[string]int)
	var distMu sync.Mutex
	var wsWg sync.WaitGroup

	for i := range *numUsers {
		wsWg.Add(1)
		go func(u *simUser) {
			defer wsWg.Done()
			conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
				HTTPHeader: http.Header{"Origin": []string{*origin}},
			})
			if err != nil {
				setupErr.Store(fmt.Errorf("ws dial %s: %w", u.username, err))
				return
			}
			conn.SetReadLimit(1 << 20)
			authBytes, _ := json.Marshal(realtime.ClientEnvelope{
				Type:  realtime.TypeAuth,
				Token: u.token,
			})
			if err := conn.Write(ctx, websocket.MessageText, authBytes); err != nil {
				_ = conn.CloseNow()
				setupErr.Store(fmt.Errorf("ws auth write %s: %w", u.username, err))
				return
			}
			_, raw, err := conn.Read(ctx)
			if err != nil {
				_ = conn.CloseNow()
				setupErr.Store(fmt.Errorf("ws auth read %s: %w", u.username, err))
				return
			}
			var ack realtime.AuthOKEvent
			if err := json.Unmarshal(raw, &ack); err != nil || ack.Type != realtime.TypeAuthOK {
				_ = conn.CloseNow()
				setupErr.Store(fmt.Errorf("ws unexpected auth_ok %s: %s", u.username, string(raw)))
				return
			}
			u.ws = conn
			u.instanceID = ack.InstanceID
			if u.instanceID == "" {
				u.instanceID = "default"
			}
			distMu.Lock()
			instanceDist[u.instanceID]++
			distMu.Unlock()
		}(users[i])
	}
	wsWg.Wait()
	if errVal := setupErr.Load(); errVal != nil {
		fmt.Fprintf(os.Stderr, "websocket connect failed: %v\n", errVal)
		os.Exit(1)
	}

	totalCommittedExpected := (*numUsers) * (*msgsPerUser)
	// Every message in a 2-person conversation is delivered as message.new to BOTH participants
	// (sender + partner), so recipient partner deliveries = totalCommittedExpected.
	var (
		sendStartMap sync.Map // clientMsgID -> time.Time
		latMu        sync.Mutex
		ackLats      = make([]time.Duration, 0, totalCommittedExpected)
		e2eLats      = make([]time.Duration, 0, totalCommittedExpected)
		totalAcks    atomic.Int64
		partnerNews  atomic.Int64
		clientErrors atomic.Int64
	)

	allDone := make(chan struct{})
	checkDone := func() {
		if totalAcks.Load() >= int64(totalCommittedExpected) && partnerNews.Load() >= int64(totalCommittedExpected) {
			select {
			case <-allDone:
			default:
				close(allDone)
			}
		}
	}

	// 4. Launch dedicated reader goroutines for all N connected users.
	readCtx, cancelReaders := context.WithCancel(ctx)
	var readersWg sync.WaitGroup
	for _, u := range users {
		readersWg.Add(1)
		go func(u *simUser) {
			defer readersWg.Done()
			for {
				_, raw, err := u.ws.Read(readCtx)
				if err != nil {
					return
				}
				now := time.Now()
				var head struct {
					Type        string       `json:"type"`
					ClientMsgID string       `json:"client_msg_id"`
					Message     chat.Message `json:"message"`
					Error       string       `json:"error"`
				}
				if json.Unmarshal(raw, &head) != nil {
					continue
				}
				switch head.Type {
				case realtime.TypeMessageAck:
					u.ackReceived.Add(1)
					totalAcks.Add(1)
					if startedVal, ok := sendStartMap.Load(head.ClientMsgID); ok {
						d := now.Sub(startedVal.(time.Time))
						latMu.Lock()
						ackLats = append(ackLats, d)
						latMu.Unlock()
					}
					checkDone()

				case realtime.TypeMessageNew:
					if head.Message.SenderID != u.id {
						u.newsReceived.Add(1)
						partnerNews.Add(1)
						if startedVal, ok := sendStartMap.Load(head.Message.ClientMsgID); ok {
							d := now.Sub(startedVal.(time.Time))
							latMu.Lock()
							e2eLats = append(e2eLats, d)
							latMu.Unlock()
						}
						checkDone()
					}

				case realtime.TypeMessageError:
					clientErrors.Add(1)
				}
			}
		}(u)
	}

	// 5. All N users send M messages concurrently over WebSocket!
	benchStart := time.Now()
	var sendersWg sync.WaitGroup
	for _, u := range users {
		sendersWg.Add(1)
		go func(u *simUser) {
			defer sendersWg.Done()
			if *pace > 0 {
				stagger := (*pace * time.Duration(u.index)) / time.Duration(*numUsers)
				if stagger > 0 {
					time.Sleep(stagger)
				}
			}
			for m := range *msgsPerUser {
				cid := fmt.Sprintf("10000000-2000-4000-8000-%06d%06d", u.index, m+1)
				frame, _ := json.Marshal(realtime.ClientEnvelope{
					Type:           realtime.TypeMessageSend,
					ConversationID: u.convID,
					ClientMsgID:    cid,
					Content:        fmt.Sprintf("Load test message #%d from %s", m+1, u.username),
				})
				sendStartMap.Store(cid, time.Now())
				if err := u.ws.Write(ctx, websocket.MessageText, frame); err != nil {
					clientErrors.Add(1)
					return
				}
				if *pace > 0 && m+1 < *msgsPerUser {
					time.Sleep(*pace)
				}
			}
		}(u)
	}
	sendersWg.Wait()

	select {
	case <-allDone:
	case <-ctx.Done():
		fmt.Fprintf(os.Stderr, "timed out waiting for deliveries: acks=%d/%d partnerDeliveries=%d/%d\n",
			totalAcks.Load(), totalCommittedExpected, partnerNews.Load(), totalCommittedExpected)
	}
	benchElapsed := time.Since(benchStart)

	// 6. Scrape /metrics?format=json while all N WebSockets are still open!
	var metricURLs []string
	if strings.TrimSpace(*upstreamsRaw) != "" {
		for _, part := range strings.Split(*upstreamsRaw, ",") {
			if trimmed := strings.TrimRight(strings.TrimSpace(part), "/"); trimmed != "" {
				metricURLs = append(metricURLs, trimmed+"/metrics?format=json")
			}
		}
	} else {
		metricURLs = []string{target + "/metrics?format=json"}
	}

	var serverSnaps []metrics.Snapshot
	for _, mURL := range metricURLs {
		resp, err := httpClient.Get(mURL)
		if err != nil {
			continue
		}
		var snap metrics.Snapshot
		if json.NewDecoder(resp.Body).Decode(&snap) == nil {
			serverSnaps = append(serverSnaps, snap)
		}
		_ = resp.Body.Close()
	}

	// 7. Gracefully close all WebSockets.
	cancelReaders()
	for _, u := range users {
		if u.ws != nil {
			_ = u.ws.Close(websocket.StatusNormalClosure, "loadtest complete")
		}
	}
	readersWg.Wait()

	durSec := math.Round(benchElapsed.Seconds()*1000) / 1000
	report := loadReport{
		TargetURL:              target,
		Users:                  *numUsers,
		Conversations:          numPairs,
		MessagesSent:           totalCommittedExpected,
		AcksReceived:           totalAcks.Load(),
		RecipientDeliveries:    partnerNews.Load(),
		DurationSeconds:        durSec,
		MessagesPerSec:         math.Round((float64(totalCommittedExpected)/benchElapsed.Seconds())*10) / 10,
		DeliveriesPerSec:       math.Round((float64(partnerNews.Load()*2)/benchElapsed.Seconds())*10) / 10,
		ClientErrors:           clientErrors.Load(),
		InstanceDistribution:   instanceDist,
		ClientAckLatency:       computeStats(ackLats),
		ClientEndToEndDelivery: computeStats(e2eLats),
		ServerMetrics:          serverSnaps,
	}

	if strings.TrimSpace(*jsonOut) != "" {
		encoded, _ := json.MarshalIndent(report, "", "  ")
		if err := os.WriteFile(*jsonOut, encoded, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "failed writing json report: %v\n", err)
		}
	}

	outJSON, _ := json.MarshalIndent(report, "", "  ")
	fmt.Println(string(outJSON))

	if *cleanupTestDB {
		if dsn, err := config.TestDatabaseURL(); err == nil {
			if db, openErr := store.Open(context.Background(), dsn); openErr == nil {
				_, _ = db.Exec(
					`DELETE FROM conversations WHERE id IN (
						SELECT conversation_id FROM conversation_members
						WHERE user_id IN (SELECT id FROM users WHERE username LIKE $1)
					)`,
					runPrefix+"%",
				)
				_, _ = db.Exec(`DELETE FROM users WHERE username LIKE $1`, runPrefix+"%")
				_ = db.Close()
			}
		}
	}
}
