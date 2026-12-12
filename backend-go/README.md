# GeoTuring Go backend

The Go backend runs alongside the production Node backend in `../backend/`.
The [game engine](internal/game/) handles two humans or a human and a
simulated AI. Phase 3 adds [concurrent sessions](internal/session/) within
one process. The HTTP server still serves health checks only.
Keep the frontend connected to Node for live play.

Requires **Go 1.27 or newer**. The server and engine use only the Go standard
library. The optional comparison test also runs Node.js.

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
| `MAX_SESSIONS` | `10000` | Positive integer limiting active and retained games combined, per process. |
| `RESULT_RETENTION` | `30s` | Positive duration for recovering completed results by game ID. |

Invalid configuration prevents startup. Ctrl+C or SIGTERM stops the listener,
drains active HTTP requests up to the shutdown timeout, then closes remaining
connections and the session manager. The session limit is an admission setting.
Measure capacity on the deployment hardware before choosing a production value.

## Concurrent sessions

The server creates one `session.Manager`. Each game runs in its own goroutine
with a single reusable timer. A slow game does not hold the registry lock
while processing commands, building updates, or waiting for deadlines.

- Call `Manager.Create` with a `game.Setup`. Creation reserves the game ID and
  all human players together. A player can have one active game. Use
  `Manager.Active` for the current match or `Manager.Lookup` for a specific ID.
- Use `Session.Apply(ctx, command)` and `Session.View(ctx, playerID)` from
  concurrent callers. The owner advances time before handling a request.
  It checks cancellation before executing queued commands. Once processing
  begins, the caller waits for the outcome and may then reuse the input.
- Assign one internal consumer to `Session.Updates()`. It receives ordered
  batches for commands and automatic deadlines. Route each detached
  `Delivery` only to its authenticated player. Keep raw events, stable IDs
  and AI metadata private. A reconnect uses a full `View`.
- Start external work only for a live `Update.AI`. Use its context and
  deadline, and return the outcome through the original session handle.
  The owner cancels obsolete tasks. It never waits for the provider.
- The inbox holds 16 requests. At 16 queued updates, new commands return
  `ErrBusy` without executing. A full inbox also returns `ErrBusy`. Three
  additional update slots keep deadlines moving even if the consumer stalls.
  After draining updates, retry with the original message ID.
- On completion, players can rematch immediately. The old game remains
  read-only until its retention deadline. Aborts discard the game after the
  final update. `Session.Close()` discards a single session. `Manager.Close()`
  stops admission and waits for all owners to stop, including retained games.
  State is held in memory and disappears on process exit.

## Game engine

Each `game.Game` represents a single round. It owns its data and performs no
I/O. One caller must serialize all access, including reads. The caller supplies
the clock, the first player, and any AI decisions, so a recorded sequence of
commands and times can be replayed without waiting for timers.

1. Call `game.New(setup, now)` with a game ID, two stable player IDs, a first
   player, and `game.DefaultRules()`. Human seats require a valid location.
   Coordinates are rounded to one decimal place on entry. An AI seat requires
   a model family.
2. Schedule the next wakeup at `g.NextDeadline()`. Call `g.AdvanceTime(now)`
   on wakeup or `g.Apply(now, command)` on input. Use nondecreasing server
   times. A deadline wins a tie with a command, and a late wakeup processes
   each transition at its original deadline.
3. **Process returned events even when a command fails.** The clock may have
   advanced the round before the command was rejected. A batch can cover
   multiple phases, so check the current phase before starting external work.
   Reschedule after each call. A zero deadline means the round is over.
4. Keep events internal. Use `StateFor` for turn updates and `MessageFor` for
   individual deliveries. Both take constant time with respect to transcript
   length. Use `View` for a detached reconnect snapshot and private results.
   Authenticate the caller before mapping a connection to a player ID.

### Default round rules

- After a 1.8-second countdown, players alternate turns of up to 25 seconds
  within a 135 second chat. Messages are limited to 400 UTF-16 code units.
  A repeated client message ID from the same player acknowledges the original
  message without changing the turn. Sends without a retry key are independent.
- Either human may lock after two messages per side. If a turn or chat expires
  earlier, the round aborts without scores. Otherwise expiry locks the chat.
- Players have 25 seconds after locking to submit one guess each. A player
  sees their own result on submission or timeout. The opponent's guess stays
  private until both sides settle. A correct identity earns one point. A
  second point depends on pin distance for humans or the exact AI family.
- AI chat commands must carry the originating `TurnStarted` number. A stale
  reply cannot take a later turn. A failed chat reply aborts the round. A
  missing or failed AI final guess preserves the human's score.

## Verify and build

Run inside `backend-go/`:

```powershell
go test -count=1 ./...
go vet ./...
go build -o ./bin/geoturing.exe ./cmd/server
```

On Linux/macOS, omit `.exe` from the build output name. On a supported platform
with the race detector prerequisites installed, also run `go test -race ./...`.
Session tests use Go's virtual clock to exercise deadlines, stalled consumers,
cancellation and cleanup. A separate concurrency test starts 1,000 independent
rounds together and checks that each game completes exactly once.
The suite covers HTTP lifecycle, configuration, game rules and 5,000 seeded
rounds, each run twice. With `node` on PATH, `TestNodeParity` also compares
scoring and round transitions against the existing Node handlers using a
virtual clock. This test needs no npm install or running services. It skips
when Node is absent. Use `-count=1` to rerun it after edits in `../backend/`.

Run the fuzz targets individually and measure the cost of an eight-message
round with final snapshots using the following commands.

```powershell
go test -run '^$' -fuzz '^FuzzCommands$' -fuzztime=10s ./internal/game
go test -run '^$' -fuzz '^FuzzCoordinates$' -fuzztime=10s ./internal/game
go test -run '^$' -bench BenchmarkRound -benchmem ./internal/game
go test -run '^$' -bench BenchmarkManagedRound -benchmem ./internal/session
```

The managed benchmark runs parallel eight-message games with registration,
command dispatch, private updates, a reconnect view, and explicit teardown.
Both benchmarks exclude network traffic, player think time, provider calls
and storage. Their results do not measure simultaneous player capacity.

## Layout and next steps

```text
cmd/server/           Process entry point, logging, and OS signals
internal/config/      Validated environment configuration
internal/game/        Round rules, events, player views, and simulations
internal/httpserver/  HTTP routes, CORS, and server lifecycle
internal/session/     Game registry, serialized commands, timers, and cleanup
```

Phase 4 will connect the client protocol to the session manager. Matchmaking,
live AI providers, persistence, and cross-server recovery remain future work.

Keep the Node backend runnable as a reference until gameplay parity, failure
handling, and equivalent-workload performance checks justify switching deployment.
