# GeoTuring Go backend

The Go backend is being developed alongside the production Node backend in
`../backend/`. This initial scaffold serves HTTP health endpoints only. Gameplay,
Socket.IO, database storage, Redis, and AI providers are not implemented yet;
keep the frontend connected to the Node backend for gameplay.

Requires **Go 1.27 or newer**. The scaffold uses only the Go standard library.

## Run

From the repository root:

```powershell
cd backend-go
go run ./cmd/server
```

The server listens on port **3001**, allowing the Node backend on port 3000 to
run alongside it. Check it with:

```powershell
Invoke-RestMethod http://localhost:3001/health
```

| Route | Response |
| --- | --- |
| `GET /` | `{"name":"GeoTuring API","status":"ok"}` |
| `GET /health` | `{"ok":true}` |

These endpoints report the HTTP process's liveness, not gameplay readiness or
external-service availability. Unknown paths return 404; unsupported methods
return 405. CORS preflight requests support GET and HEAD.

## Configuration

The server reads the process environment. `.env.example` is a reference and is
**not loaded automatically**. For example, in PowerShell:

```powershell
$env:PORT = "3001"
$env:FRONTEND_URL = "http://localhost:5173"
$env:LOG_LEVEL = "debug"
go run ./cmd/server
```

| Variable | Default | Purpose |
| --- | --- | --- |
| `PORT` | `3001` | Listen on all interfaces at this port; accepts 1–65535. |
| `FRONTEND_URL` | `http://localhost:5173` | One HTTP(S) origin, without a trailing slash, or `*`. Controls browser CORS responses; it is not authentication. |
| `LOG_LEVEL` | `info` | Structured JSON log level: `debug`, `info`, `warn`, or `error`. |
| `SHUTDOWN_TIMEOUT` | `10s` | Positive duration allowed for active HTTP requests to finish on shutdown. |

Invalid configuration prevents startup. Ctrl+C or SIGTERM stops the listener
and drains active HTTP requests up to the shutdown timeout, then closes remaining
connections. Future upgraded socket connections will need separate draining.

## Verify and build

Run inside `backend-go/`:

```powershell
go test ./...
go vet ./...
go build -o ./bin/geoturing.exe ./cmd/server
```

On Linux/macOS, omit `.exe` from the build output name. On a supported platform
with the race detector prerequisites installed, also run `go test -race ./...`.
Tests cover configuration, HTTP responses, CORS, request draining, and forced
shutdown after the grace period.

## Layout and next steps

```text
cmd/server/           Process entry point, logging, and OS signals
internal/config/      Validated environment configuration
internal/httpserver/  HTTP routes, CORS, and server lifecycle
```

Future work should introduce explicit game states and one authoritative owner
per game, then implement the client protocol, matchmaking, provider cancellation
and admission limits, and reliable result persistence. Cross-server ownership
and recovery require explicit design; this scaffold does not implement them.

Keep the Node backend runnable as a reference until gameplay parity, failure
handling, and equivalent-workload performance checks justify switching deployment.
