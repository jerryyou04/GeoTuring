# GeoTuring Go backend

The Go backend runs alongside the production Node backend in `../backend/`.
Phase 5 adds reconnectable matchmaking and AI fallback scheduling to the
existing Socket.IO transport, [game engine](internal/game/) and
[session manager](internal/session/). The Go server runs human rounds in
one process. Tests use a scripted AI worker. Live AI opponents still require
Node.

Requires **Go 1.27 or newer**. The WebSocket transport uses
`github.com/coder/websocket`. The engine and session manager use the
standard library. Integration tests also use Node.js.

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
| `GET /socket.io/` | Engine.IO 4 handshake, WebSocket connection or long poll |
| `POST /socket.io/` | Incoming frames from polling clients |

The health routes report process liveness. The socket endpoint also handles
browser preflight requests and checks the configured origin on each request.

## Play a local human round

With Go running, start Vite in a second PowerShell terminal from the repo root.
Install the frontend dependencies first if needed.

```powershell
cd frontend
$env:NEXT_PUBLIC_SOCKET_URL = "http://localhost:3001"
npm run dev -- --port 5173 --strictPort
```

Open `http://localhost:5173` in two separate browser profiles, such as a
normal window and a private window. Tabs sharing storage have the same player
ID and will take over the same seat. Allow location access in each profile,
start a game in both, and exchange two messages each to unlock guessing.
Refresh one window during chat or guessing to exercise recovery.

Only the socket URL changes. History, leaderboard and other HTTP features
still require Node. To return to the default sockets, restart Vite in a
fresh terminal with the original environment.

## Real-time protocol

The [transport](internal/realtime/) supports the default namespace, JSON
events and numeric acknowledgements used by `frontend/src/main.tsx`. The
frontend tries WebSocket first and can fall back to HTTP polling. Each
connection stays on its initial transport. Binary attachments, additional
namespaces and in-place polling upgrades are outside this implementation.

- `queue:join` pairs two distinct connected players immediately. An active game
  takes precedence over a new search or a request for an AI opponent.
  A second connection for a waiting player takes over the search. The old
  socket receives `queue:superseded` and cannot cancel the replacement.
- `clock:sync` and `chat:message` support acknowledgements. Chat retries
  return the original message without broadcasting it twice. Only the
  sender receives their client message ID.
- `session:resume` uses the existing anonymous player ID to find an active
  game. Supply the game ID as well for a retained result. A replacement
  socket supersedes the previous one. This is the existing browser identity
  model. Anyone possessing that player ID can reclaim the seat. There is
  no independent account authentication.
- A resume snapshot includes an internal revision. The transport skips
  earlier queued updates for that seat. Private results and later opponent
  guesses are delivered separately. Place names stay unavailable until
  geocoding is connected.
- Incoming payloads are limited to 16 KiB. Each connection has a 64-frame
  output queue. A stalled client disconnects and can resume from the
  authoritative game state. Heartbeats run every 10 seconds with a
  15-second response timeout. Shutdown also closes upgraded connections.

## Matchmaking and recovery

`queue:leave` ends the search immediately. A disconnect instead reserves the
player's queue entry for **five seconds**. Send `queue:join` with the same
player ID to recover the original `queuedAt`, rounded location and fallback
deadline. Disconnected players cannot be paired, and everyone else can keep
matching. After expiry a fresh search requires a valid location.

The [queue](internal/realtime/queue.go) keeps at most one connected player
waiting. It indexes disconnected entries by player ID and expires them in
disconnect order. One timer covers the entire queue. At most `MAX_CONNECTIONS`
disconnected entries are kept per process, evicting the oldest first.

`cmd/server` runs without an AI worker. Players wait for another human and
`queue:test_ai` returns `ai_unavailable`. When a worker is supplied to
`realtime.New`, the queue picks a random **2–40 second** fallback delay once
per search. A human match cancels the fallback. A player returning after the
deadline but within the grace period gets a waiting human if available,
otherwise the AI match starts immediately. With a worker, `queue:test_ai`
can request a specific model family without waiting.

The [worker channel](internal/realtime/ai.go) carries the conversation text,
speaker roles, model family and turn information. It omits player identifiers,
location metadata and human guesses. Workers should honor the job's context
and deadline and return decisions through `AIJob.Submit`. Keep the channel
open until the server closes. A full channel triggers the engine's existing
failure rules for replies and guesses.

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
| `FRONTEND_URL` | `http://localhost:5173` | One HTTP(S) origin without a trailing slash, or `*`. Controls CORS and socket origin checks. |
| `LOG_LEVEL` | `info` | Structured JSON log level: `debug`, `info`, `warn`, or `error`. |
| `SHUTDOWN_TIMEOUT` | `10s` | Positive duration allowed for active HTTP requests to finish on shutdown. |
| `MAX_SESSIONS` | `10000` | Positive integer limiting active and retained games combined, per process. |
| `MAX_CONNECTIONS` | `25000` | Positive integer limiting open WebSocket and polling clients together. |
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

The browser tests start a local HTTP listener and use the frontend's installed
`socket.io-client`. `TestBrowserClient` plays a human round across both
transports and checks retries, supersession, private results and recovery
after completion. `TestBrowserClientFallback` reconnects during matchmaking
and plays through the final reveal against a scripted worker. Both tests
skip if Node or the frontend dependency is missing.
Run `go test -count=1 -v -run TestBrowserClient ./internal/realtime` to
check that both executed.

Run the fuzz targets individually and measure the cost of an eight-message
round with final snapshots using the following commands.

```powershell
go test -run '^$' -fuzz '^FuzzCommands$' -fuzztime=10s ./internal/game
go test -run '^$' -fuzz '^FuzzCoordinates$' -fuzztime=10s ./internal/game
go test -run '^$' -fuzz '^FuzzDecodeEvent$' -fuzztime=10s ./internal/realtime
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
internal/realtime/    Socket transport, matchmaking, player attachments and AI jobs
internal/session/     Game registry, serialized commands, timers, and cleanup
```

Phase 6 will connect live AI providers and implement opponent behavior.
Persistence and cross-server recovery remain future work.

Keep the Node backend runnable as a reference until gameplay parity, failure
handling, and equivalent-workload performance checks justify switching deployment.
