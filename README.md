# ⚡ go-load-balancer

A **production-grade HTTP Load Balancer** built from scratch in Go — designed as a deep-dive learning project covering Go concurrency, network programming, and real-world system design patterns.

> Built step-by-step to understand *how* load balancers like NGINX and Envoy work under the hood.

---

## 📋 Table of Contents

- [Overview](#overview)
- [Features](#features)
- [Architecture](#architecture)
- [Project Structure](#project-structure)
- [How It Works](#how-it-works)
  - [Step 1 — Reverse Proxy Core](#step-1--reverse-proxy-core)
  - [Step 2 — Server Pool & Round-Robin](#step-2--server-pool--round-robin)
  - [Step 3 — Active Health Checks](#step-3--active-health-checks)
  - [Step 4 — Passive Health Checks & Retries](#step-4--passive-health-checks--retries)
  - [Step 5 — YAML Config & Graceful Shutdown](#step-5--yaml-config--graceful-shutdown)
- [Getting Started](#getting-started)
- [Configuration](#configuration)
- [Key Go Concepts Learned](#key-go-concepts-learned)
- [Roadmap](#roadmap)

---

## Overview

Most "load balancer tutorials" show a 30-line script. This project is different. It's built the way a senior engineer would approach it:

- **Clean package separation** — each concern lives in its own package
- **Concurrency-safe by design** — uses `sync/atomic` and `sync.RWMutex` correctly
- **Resilient** — automatically retries failed requests on healthy backends
- **Observable** — logs every routing decision, health check, and failure
- **Production-ready lifecycle** — handles OS signals for zero-downtime restarts

---

## Features

| Feature | Implementation |
|---|---|
| HTTP Reverse Proxying | `net/http/httputil.ReverseProxy` |
| Round-Robin Load Balancing | Atomic counter with modulo wrap |
| Active Health Checks | TCP ping via `net.DialTimeout` on a `time.Ticker` goroutine |
| Passive Health Checks | `proxy.ErrorHandler` marks backends dead on live failures |
| Automatic Retries | Up to 3 retries per backend, then reroutes to the next alive backend |
| YAML Configuration | `gopkg.in/yaml.v3` with sensible defaults |
| Graceful Shutdown | `os/signal` + `http.Server.Shutdown` with 30s drain timeout |
| Production Timeouts | `ReadTimeout`, `WriteTimeout`, `IdleTimeout` on the HTTP server |

---

## Architecture

```
                        ┌─────────────────────────────┐
                        │        Load Balancer         │
                        │         :8080                │
                        └──────────────┬──────────────┘
                                       │
                         ┌─────────────▼─────────────┐
                         │        lbHandler           │
                         │   (server/server.go)       │
                         │  checks attempts > 3       │
                         └─────────────┬─────────────┘
                                       │
                         ┌─────────────▼─────────────┐
                         │        ServerPool          │
                         │      (pool/pool.go)        │
                         │   GetNextPeer() [atomic]   │
                         └──┬──────────┬──────────┬──┘
                            │          │          │
                     ┌──────▼──┐ ┌─────▼───┐ ┌───▼─────┐
                     │Backend 1│ │Backend 2│ │Backend 3│
                     │  :8081  │ │  :8082  │ │  :8083  │
                     │ Alive:✅│ │Alive:❌ │ │ Alive:✅│
                     └─────────┘ └─────────┘ └─────────┘
                                       ▲
                         ┌─────────────┴─────────────┐
                         │   Background Health Check  │
                         │   TCP ping every 10s       │
                         │   (goroutine in main.go)   │
                         └───────────────────────────┘
```

---

## Project Structure

```
load-balancer-go/
│
├── main.go               # Entry point: wires config → pool → server → lifecycle
│
├── config.yaml           # User-editable: port, backends, health interval
│
├── config/
│   └── config.go         # Parses config.yaml into typed Go structs
│
├── backend/
│   └── backend.go        # Backend struct: URL, Alive state, ReverseProxy
│                         # Thread-safe SetAlive/IsAlive via sync.RWMutex
│
├── pool/
│   └── pool.go           # ServerPool: manages all backends
│                         # Round-robin selection (atomic counter)
│                         # Active health check (TCP ping)
│                         # MarkBackendStatus (passive health check support)
│
├── server/
│   └── server.go         # HTTP handler with retry budget
│                         # context keys for retry/attempt tracking
│
├── go.mod
└── go.sum
```

### Package Responsibility Map

```
main.go       →  Lifecycle  (boot, wire everything together, shutdown)
config/       →  Configuration  (what to run and how)
backend/      →  State of ONE server  (is it alive or dead?)
pool/         →  State of ALL servers  (who is next, health checks)
server/       →  HTTP request routing  (pick peer, retry on failure)
```

---

## How It Works

### Step 1 — Reverse Proxy Core

Every Layer-7 load balancer is fundamentally a **Reverse Proxy**. The client talks to us; we talk to the backend on the client's behalf and forward the response back.

Go's `httputil.ReverseProxy` handles the heavy lifting:
- Rewrites the `Host` header to match the backend
- Maintains a **persistent connection pool** to each backend (HTTP keep-alive)
- Streams chunked transfer-encoded responses back to the client

```
Client ──► LB :8080 ──► Backend :8081
                ◄──────────────────
```

---

### Step 2 — Server Pool & Round-Robin

The `ServerPool` holds a slice of `*Backend` pointers and an atomic `uint64` counter.

**Why `sync/atomic` instead of `sync.Mutex`?**

With a mutex, every single request would have to wait for a lock just to increment a counter. With `atomic.AddUint64`, the CPU hardware guarantees the increment in a single uninterruptible instruction — no lock contention, no goroutine blocking.

```go
// nextIndex gets the next backend index without any lock
func (s *ServerPool) NextIndex() int {
    return int(atomic.AddUint64(&s.current, 1) % uint64(len(s.backends)))
}
```

**Round-Robin with dead-server skipping:**
```
Backends: [A, B(dead), C]

Request 1 → idx=0 → A ✅
Request 2 → idx=1 → B(dead) → skip → idx=2 → C ✅
Request 3 → idx=0 → A ✅
```

When a live server is found after skipping dead ones, the atomic counter is updated to point at that live index — ensuring the next request continues from there and doesn't wastefully re-scan the dead ones.

---

### Step 3 — Active Health Checks

A background goroutine runs every `health_check_interval` (configurable in `config.yaml`). It attempts a **TCP connection** to each backend's `host:port`.

**Why TCP ping and not HTTP?**
- TCP is ~10x cheaper — no HTTP parsing, no request body, no response reading
- If the port is open, the process is running — that's sufficient for health signalling
- Protocol-agnostic — works for gRPC, WebSocket, and plain HTTP backends equally

```
Every 10 seconds (configurable):
  for each backend:
    net.DialTimeout("tcp", host:port, 2s)
    → success  → SetAlive(true)
    → timeout  → SetAlive(false)
    → refused  → SetAlive(false)
```

**Thread safety of the `Alive` field:**

The `Alive` boolean is guarded by `sync.RWMutex` inside the `Backend` struct:
- **Health checker goroutine** → takes an exclusive **write lock** via `SetAlive`
- **Every request goroutine** → takes a shared **read lock** via `IsAlive`

Multiple requests can read `Alive` simultaneously without blocking each other. The write lock only blocks readers for the microsecond it takes to flip the boolean — the correct pattern for read-heavy shared state.

---

### Step 4 — Passive Health Checks & Retries

Active checks run every N seconds, leaving a window where a just-crashed backend can still receive traffic. **Passive health checks** close this gap by detecting failures *during live requests*.

Each backend's `proxy.ErrorHandler` fires immediately when a connection fails:

```
Request → Backend 2 → FAILED (connection refused)
               ↓
       ErrorHandler fires
               ↓
  retries < 3 → retry same backend (handles transient TCP hiccups)
               ↓
  retries == 3 → MarkBackendStatus(Backend 2, dead)  ← passive check!
                 increment "attempts" in context
                 re-invoke lbHandler → GetNextPeer() picks Backend 3
                 ↓
       Request succeeds on Backend 3 ✅
```

**How state is passed between handler invocations — `context.WithValue`:**

`context.WithValue` injects retry and attempt counters directly into the `*http.Request` without modifying any function signatures. Typed context keys (`type contextKey int`) prevent collisions with any other package that also uses context values.

**Retry budget:**

| Level | Limit | Handles |
|---|---|---|
| Per-backend retries | 3 | Transient TCP errors (brief hiccup) |
| Cross-backend reroutes | 3 | Backend crashes, dead pools |
| Final fallback | — | `503 Service Unavailable` |

---

### Step 5 — YAML Config & Graceful Shutdown

**Configuration** is loaded from `config.yaml` at startup. No URLs or timings are hardcoded in the binary. Operators can add or adjust backends by editing only the YAML file.

`time.Duration` fields accept human-readable Go duration strings: `10s`, `1m`, `500ms`. These are parsed natively by `gopkg.in/yaml.v3`.

**Graceful Shutdown** is implemented correctly in two goroutines:

```go
// Goroutine 1: HTTP server runs in background, never blocks main()
go func() {
    if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
        log.Fatal(err)
    }
}()

// main() continues here and blocks on the OS signal channel
quit := make(chan os.Signal)
signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
<-quit  // blocks until Ctrl+C or SIGTERM from Kubernetes/systemd

// Goroutine 1 will stop accepting new connections
// but finishes all in-flight requests within 30 seconds
ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
defer cancel()
srv.Shutdown(ctx)
```

**Why the server must run in a goroutine:**

`ListenAndServe` is a blocking call. If called directly in `main()`, everything after it (the signal channel setup) is **unreachable code** and graceful shutdown never works. By moving the server into a goroutine, `main()` stays free to block on the signal channel — which is exactly what we want.

**Shutdown lifecycle when Kubernetes stops the pod:**

```
Pod marked for deletion → SIGTERM sent → <-quit unblocks
        │
        ▼
srv.Shutdown(30s timeout) called
        │
        ├── Stops accepting new TCP connections
        ├── Waits for all active handlers to return
        └── Force-closes after 30s if any are stuck
        │
        ▼
"Server exited" logged → process exits with code 0 ✅
New pod is already running and serving traffic
```

---

## Getting Started

### Prerequisites

- Go 1.21 or later
- Git

### Clone & Install

```bash
git clone https://github.com/OFFICIALNITIN/load-balancer-go.git
cd load-balancer-go
go mod tidy
```

### Start Mock Backend Servers

Open **three separate terminals** and run a lightweight HTTP server in each:

```bash
# Terminal 1
python3 -m http.server 8081

# Terminal 2
python3 -m http.server 8082

# Terminal 3
python3 -m http.server 8083
```

### Run the Load Balancer

```bash
go run main.go
```

Expected startup output:
```
2024/04/08 Config loaded: port=8080, backends=3, health_interval=10s
2024/04/08 Backend http://localhost:8081 is up
2024/04/08 Backend http://localhost:8082 is up
2024/04/08 Backend http://localhost:8083 is up
2024/04/08 Load Balancer starting on port :8080
```

### Test Load Distribution

```bash
# Send 9 requests — each backend should get exactly 3
for i in {1..9}; do curl -s -o /dev/null -w "%{http_code}\n" http://localhost:8080; done
```

### Test Failure Recovery

Kill the Python server on port 8082 (Ctrl+C in Terminal 2), then send requests:

```bash
curl http://localhost:8080
```

The load balancer will:
1. Try to reach `8082` → fail
2. Retry up to 3 times on `8082` → all fail
3. Immediately mark `8082` as dead (passive health check)
4. Re-route to `8081` or `8083`
5. Your request returns successfully — no `503` seen by the user ✅

Restart the Python server on 8082. Within 10 seconds the active health check will detect it and add it back into rotation automatically.

### Test Graceful Shutdown

While requests are in-flight, send `SIGINT` (Ctrl+C) to the load balancer:

```
^C
2024/04/08 Shutdown signal received. Draining in-flight requests...
2024/04/08 Server exited
```

All in-flight requests complete before the process exits.

---

## Configuration

Edit `config.yaml` in the project root:

```yaml
# Port the load balancer listens on
port: 8080

# How often to actively ping all backends (Go duration format)
# Accepted formats: 5s, 30s, 1m, 500ms
health_check_interval: 10s

# List of backend servers to distribute traffic across
backends:
  - url: "http://localhost:8081"
  - url: "http://localhost:8082"
  - url: "http://localhost:8083"
  # Add more backends — no code changes or recompilation needed
  # - url: "http://10.0.0.5:8080"
  # - url: "http://my-service.internal:3000"
```

**Defaults applied if a field is missing:**

| Field | Default |
|---|---|
| `port` | `8080` |
| `health_check_interval` | `10s` |

---

## Key Go Concepts Learned

| Concept | File | Why It Matters |
|---|---|---|
| `httputil.ReverseProxy` | `main.go` | Core proxying engine, built-in connection pooling |
| `sync/atomic` | `pool/pool.go` | Lock-free counter — zero contention for round-robin |
| `sync.RWMutex` | `backend/backend.go` | Many readers, one writer — correct for `Alive` state |
| `goroutine` + `time.Ticker` | `main.go` | Background health check without blocking the server |
| Server in a goroutine | `main.go` | Keeps `main()` free for signal handling |
| `context.WithValue` | `server/server.go`, `main.go` | Pass retry/attempt state across handler invocations |
| Typed context keys | `server/server.go` | Prevent key collisions across packages |
| `proxy.ErrorHandler` | `main.go` | Hook into proxy failures for passive health checks |
| `os/signal` + `syscall.SIGTERM` | `main.go` | Catch Kubernetes/systemd shutdown signals |
| `http.Server.Shutdown` | `main.go` | Drain in-flight requests before process exits |
| `http.ErrServerClosed` | `main.go` | Distinguish clean shutdown from a real server crash |
| YAML struct tags | `config/config.go` | Map YAML keys to Go struct fields cleanly |

---

## Roadmap

| Step | Feature | Concepts |
|---|---|---|
| Step 6 | **Prometheus Metrics** — `/metrics` endpoint | Instrumentation, counters, gauges, histograms |
| Step 7 | **Least Connections Algorithm** — route to least-busy backend | Active connection tracking, atomic counters |
| Step 8 | **Weighted Round-Robin** — more traffic to powerful backends | Weight-based selection, config extension |
| Step 9 | **Rate Limiting** — protect backends from spikes | Token bucket algorithm, middleware |
| Step 10 | **Docker + docker-compose** — one command to run everything | Containerization, multi-service networking |
| Step 11 | **Hot Config Reload** — update backends without restart | `fsnotify`, SIGHUP handling |

---

## License

MIT — build on it, learn from it, break it.
