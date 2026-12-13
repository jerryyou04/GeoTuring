# GeoTuring Go backend

The Go backend runs alongside the production Node backend in `../backend/`.
Phase 10 adds [load testing](#load-testing), a readiness probe and failure
drills. The [measurements and rollout plan](../docs/qa/go-phase-10.md)
recommend staging one Go server first. Optional [cluster mode](#cluster-mode)
lets multiple Go servers match players, route reconnects and share an admin dashboard.

Requires **Go 1.27 or newer**. The WebSocket transport uses
`github.com/coder/websocket`. The engine and session manager use the
standard library. Integration tests also use Node.js.

## Run

Check the environment before starting. If `DATABASE_URL` is set, the server
initializes the history schema and records completed games. Use dedicated
development services or leave both storage URLs empty. Set
`GEOCODING_ENABLED=false` to keep map guesses local.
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
| `GET /ready` | HTTP 200 with `{"ready":true}` or HTTP 503 with `{"ready":false}` |
| `GET /socket.io/` | Engine.IO 4 handshake, WebSocket connection or long poll |
| `POST /socket.io/` | Incoming frames from polling clients |
| `GET /api/history?playerId=…` | Newest 100 completed games for this browser ID |
| `GET /api/leaderboard?page=1&pageSize=25` | Players ranked by games played, with identity accuracy |
| `POST /api/name` | Save a display name from a JSON body containing `playerId` and `name` |

Use `/health` to check process liveness and `/ready` to decide whether to send
new traffic. Readiness checks the socket server, the local lease and Redis
registration in cluster mode, and PostgreSQL when configured. The checks share
a one-second context. Leaderboard Redis, geocoding and OpenRouter outages do
not take the entire server out of rotation. The socket endpoint also handles
browser preflight requests and checks the configured origin on each request.

## Play a local human round

With Go running, start Vite in a second PowerShell terminal from the repo root.
Install the frontend dependencies first if needed.

```powershell
cd frontend
$env:NEXT_PUBLIC_API_URL = "http://localhost:3001"
$env:NEXT_PUBLIC_SOCKET_URL = "http://localhost:3001"
npm run dev -- --port 5173 --strictPort
```

Open `http://localhost:5173` in two separate browser profiles, such as a
normal window and a private window. Tabs sharing storage have the same player
ID and will take over the same seat. Allow location access in each profile,
start a game in both, and exchange two messages each to unlock guessing.
Refresh one window during chat or guessing to exercise recovery.

The API and socket URLs now point at the same Go process. With storage
configured, check `/history` and `/leaderboard` after the final reveal.
Restart Vite with the original environment to return to Node.

## Cluster mode

Leave all three settings empty for single-server play. To run multiple
replicas, configure all three in the Go process environment on each server.

| Setting | Value |
| --- | --- |
| `CLUSTER_REDIS_URL` | Same dedicated Redis database on every replica. Use one writable primary with Lua enabled, no eviction and no unrelated writers. The scripts use multiple keys and require a single Redis shard. |
| `CLUSTER_ADVERTISE_URL` | Unique private HTTP(S) origin for this replica, including any nonstandard port, without a trailing slash. Every other replica must be able to reach this exact process. |
| `CLUSTER_SECRET` | Same high-entropy random secret on every replica, at least 32 bytes. Keep it out of frontend settings, logs and version control. |

For local testing, use two terminals with different `PORT` values such as
`3001` and `3002`. Set the corresponding private origins to
`http://127.0.0.1:3001` and `http://127.0.0.1:3002`. Supply the same secret
and Redis database to both. The [two-process test](#verify-and-build)
automates this without needing a locally installed Redis server.

In a deployment, expose the public API and Socket.IO through a load balancer
with WebSocket support. Keep `/socket.io/cluster/` private at the edge. Use
TLS for traffic between hosts and for Redis. Point the frontend at the load
balancer. No sticky sessions are required. Consistent routing for long polling
reduces proxy traffic. Keep the same frontend origin, database, leaderboard,
AI, admin and retention settings on each server. `REDIS_URL` controls the
leaderboard separately from `CLUSTER_REDIS_URL`.

### How a match is routed

1. A [Redis script](internal/cluster/queue.lua) atomically checks the
   player's current game, handles queue recovery and pairs the next two
   players. A disconnected ticket retains its rough location and original AI
   deadline for five seconds. Waiting connections check for a match every
   80 ms. The same script resolves races with AI fallback and cancellation.
2. The server receiving the second player reserves the game locally and
   publishes its route. For AI rounds the player's server owns the game.
   Unpublished reservations expire in six seconds. Each server must have
   capacity for the matches it accepts. A full owner can reject a match.
3. The owner runs the timers, AI turns, scoring, reveals and history writes.
   A remote player uses a private WebSocket between the receiving server and
   the owner. Redis stores queue metadata and routing records. Chat and game
   commands travel directly between servers. A reconnect through any healthy
   server reaches the same owner, including during result retention.
4. The admin endpoint requests one snapshot per live server and returns a
   combined view. If a member cannot respond, the endpoint returns 503 to
   avoid showing a partial count. The login token works across replicas.

### Failure and capacity limits

Each process registers a unique boot ID and renews its 15-second Redis lease
every three seconds. When Redis is unreachable, new matches and reconnects
cannot be coordinated. A server that cannot renew stops serving before the
lease expires. After an owner disappears, stale routes expire and players
can queue again. **An owner crash loses its in-memory games and retained
results.** Committed history remains available. Allow live games to finish
before removing owners during maintenance.

Size `MAX_SESSIONS` and `AI_MAX_CONCURRENT_REQUESTS` per process.
`MAX_CONNECTIONS` limits public connections and independently limits incoming
private seat connections to the same number. Budget for outbound connections
as well. The cluster shares one public Nominatim request budget. When it is
busy a map guess can keep its score without a place label.

## History and leaderboard

Set `DATABASE_URL` to a PostgreSQL connection string in the server environment.
The server applies the [additive schema](internal/store/schema.sql) to the
same `game_history` table used by Node. A configured database must be
reachable at startup. With no URL, gameplay continues and history returns
`{"enabled":false,"games":[]}`.

Set `REDIS_URL` to enable display names and leaderboard pages. With both
services configured, Go populates Redis from PostgreSQL at startup and
refreshes the affected players after each committed batch. It writes absolute
game counts and identity scores into `lb:games` and `lb:read`. Names in
`lb:names` survive a score rebuild. Redis alone can serve an existing
leaderboard and store names. New scores require PostgreSQL. Score updates
assume append-only history. Redis rejects older counts from a slower replica.

- Each completed game saves one row per human in the same transaction.
  Rows contain the player's view of the chat, final guesses, scores and
  map coordinates. Only the sender's view includes their message retry IDs.
  A missed guess still settles the round. Aborted games leave no rows.
  Both views include any resolved place labels. The writer can save other
  rounds while one round waits for a lookup.
- The browser's anonymous player ID remains the credential for reading
  history and changing a name. Anyone with the ID can perform those actions.
  Rankings omit IDs and show a nickname or the existing short fallback name.
- A single writer batches up to 64 rounds. Retries use the unique
  `(player_id, session_id)` key. Redis synchronization runs separately so an
  outage there does not delay PostgreSQL writes. Both views can briefly lag
  the result shown in the game.
- The server reserves one write slot per running game until abort or commit.
  If active games and uncommitted results together reach `MAX_SESSIONS`,
  new matches receive a capacity error. PostgreSQL failures retry with
  backoff. Shutdown allows up to `SHUTDOWN_TIMEOUT` for storage to drain
  after the game owners stop. A crash or expired shutdown window can lose
  uncommitted results. A later restart rebuilds rankings from committed rows.

## Place labels

After the engine accepts a valid map pin, the [resolver](internal/geo/) sends
the submitted coordinates to the configured provider. This applies to both
human and AI guesses. The player's IP location, browser ID and chat stay out
of these requests. Set `GEOCODING_ENABLED=false` to disable lookups.

Scores appear immediately. An unresolved pin has `locationPlaceStatus` set
to `pending`. The browser gets a `guess:place` update with the session ID,
target (`self` or `opponent`), status and place. Each player sees the
opponent's label only once the game reveals the opponent's guess. Reconnecting
restores the latest status. Water, distant results, errors and timeouts leave
the label unavailable and preserve the score.

Set `GEOAPIFY_API_KEY` to use Geoapify. Otherwise Go uses Nominatim with at
most one request start per second across a deployment. Use a managed provider for
higher traffic. Only point `GEOCODING_BASE_URL` at a trusted endpoint since
it receives coordinates and any configured provider key.

The process shares requests within a 0.01° grid cell, keeps up to 500 cached
results and limits outstanding lookups to 32 distinct cells. The default
2.5-second deadline includes queue time. Excess work returns unavailable.
Labels expire after 30 days and empty results after one day. Transient
failures can be retried on the next guess. See the [example settings](.env.example)
for overrides and the [shared provider guidance](../docs/configuration.md#reverse-geocoding-options).

## Admin console

Configure `ADMIN_URL` and `ADMIN_PASSWORD` in the Go process environment.
Both must be nonblank. Use a single segment of 1–128 letters, digits, hyphens
or underscores, excluding `history` and `leaderboard`. Follow the local play
instructions and visit `http://localhost:5173/<ADMIN_URL>` in the frontend.
Keep the password out of frontend settings. Use HTTPS outside local development.

| Endpoint under `/admin/<ADMIN_URL>` | Access and response |
| --- | --- |
| `GET /status` | Confirms that the candidate path is enabled |
| `POST /login` | Accepts a JSON password and returns a bearer token and expiration in Unix milliseconds |
| `GET /rooms` | Requires a token. Shows the queue, rooms, rough locations, transcripts and AI status across connected replicas |
| `GET /history` | Requires a token. Shows PostgreSQL history with player IDs and transcripts. Supports `page`, `pageSize` (up to 100) and a case-insensitive partial `playerId` filter |

Tokens last 12 hours. A single-server restart invalidates them. In cluster
mode, rotating the shared secret or admin credentials invalidates them. The rooms view includes
completed games during result retention. The history endpoint returns
`enabled: false` when PostgreSQL is disabled. Access to admin history also
grants access to the browser IDs used for seat recovery. Treat the console
and tokens as privileged.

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
  guesses are delivered separately. [Place labels](#place-labels) follow
  the same visibility rules.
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

The [single-server queue](internal/realtime/queue.go) keeps at most one connected player
waiting. It indexes disconnected entries by player ID and expires them in
disconnect order. One timer covers the entire queue. At most `MAX_CONNECTIONS`
disconnected entries are kept per process, evicting the oldest first.

Without AI configuration, players wait for another human and
`queue:test_ai` returns `ai_unavailable`. When AI is enabled,
the queue picks a random **2–40 second** fallback delay once
per search. A human match cancels the fallback. A player returning after the
deadline but within the grace period gets a waiting human if available,
otherwise the AI match starts immediately. With a worker, `queue:test_ai`
can request a specific model family without waiting.

## AI opponents

Set `OPENROUTER_API_KEY` and `OPENROUTER_CHAT_PROMPT` in the Go process
environment before starting the server. Use the same private prompt values
as the Node service. Add `OPENROUTER_GUESS_PROMPT` to let the AI make a
final guess. A missing guess prompt or `AI_OPPONENT_GUESS_ENABLED=false`
disables only that guess. The startup log reports which features are enabled.
Keep these values out of frontend variables and version control.

To try a round, use the [local play instructions](#play-a-local-human-round)
with one browser profile. Start a search and wait for the AI fallback. Live
requests use the configured OpenRouter account and can incur charges.

- The chat prompt supports `{{CLOCK_CONTEXT}}`, `{{PERSONA_INSTRUCTIONS}}`,
  `{{#OPENING}}...{{/OPENING}}` and `{{#REPLY}}...{{/REPLY}}`. The opening
  block applies when the AI speaks first. The same persona and assigned city
  persist throughout the match. The clock includes UTC and local time.
- The guess prompt receives the transcript labeled `YOU` and `THEM`.
  Request JSON with a `verdict` of `human` or `ai`, optional `latitude` and
  `longitude` for a human, `model` for an AI, and a short `reason`.
- OpenRouter receives the configured prompts and recent chat text. Chat
  requests also carry a random per-match key, separate from the browser
  session ID. OpenRouter receives no player IDs, location metadata, client
  message IDs or submitted guesses. Anything a player types can be part of the text.
- A failed chat request ends the game without a score. A failed final guess
  gets one retry within the original guessing window. If both fail, the
  player's score stands. Locking, expiry and shutdown cancel obsolete work.

The [example configuration](.env.example) lists model overrides for ChatGPT,
Gemini, Claude and Grok, plus request timeouts, token limits, reasoning
settings and optional attribution headers. The defaults mirror Node's adapter.

| Variable | Default | Purpose |
| --- | --- | --- |
| `AI_MAX_CONCURRENT_REQUESTS` | `64` | Maximum simultaneous provider calls per Go process. The waiting queue holds twice this many jobs. |
| `OPENROUTER_MAX_CONTEXT_MESSAGES` | `10` | Number of recent messages included in each request. |
| `AI_TYPING_WPM` / `AI_TYPING_WPM_STDDEV` | `60` / `14` | Mean and standard deviation for simulated typing speed. |
| `AI_HOSTILE_TRIGGERS` | `[]` | JSON array of case-insensitive substrings that increase the chance of an early lock once eligible. |

Typing delays use the time already spent waiting for a reply and release the
provider slot. When the waiting queue fills, new jobs follow the failure
rules above. Size the pool for the account's capacity. The concurrency limit
does not enforce a requests-per-minute or spending limit.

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
| `PORT` | `3001` | TCP port from 1 to 65535. |
| `GEOTURING_BIND_HOST` | empty | Listen on all interfaces by default. Set to `127.0.0.1` for local access only. |
| `FRONTEND_URL` | `http://localhost:5173` | One HTTP(S) origin without a trailing slash, or `*`. Controls CORS and socket origin checks. |
| `LOG_LEVEL` | `info` | Structured JSON log level: `debug`, `info`, `warn`, or `error`. |
| `SHUTDOWN_TIMEOUT` | `10s` | Positive duration allowed for active HTTP requests to finish on shutdown. |
| `MAX_SESSIONS` | `10000` | Positive integer limiting active and retained games combined, per process. |
| `MAX_CONNECTIONS` | `25000` | Positive integer limiting open WebSocket and polling clients together. |
| `RESULT_RETENTION` | `30s` | Positive duration for recovering completed results by game ID. |
| `DATABASE_URL` | empty | Optional PostgreSQL URL for the history table. |
| `REDIS_URL` | empty | Optional Redis URL for rankings and display names. |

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
  Live and resumable sessions disappear on process exit. Committed history
  remains in PostgreSQL.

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
and plays through the final reveal against a scripted worker.
`TestBrowserClientOpenRouter` exercises the Go worker with simulated HTTP
responses, including a provider outage. These tests skip when Node or the
frontend dependency is missing. `TestNodeOpenRouterParity` compares request
bodies with the existing Node adapter for all four families. `TestPlaceParity`
checks label parsing against Node. No provider credentials or external calls
are needed.

```powershell
go test -count=1 -v -run 'TestBrowserClient|TestNodeOpenRouterParity' ./internal/realtime ./internal/ai
```

After changing the location pools in `../backend/ai/common.js`, regenerate
the Go copy with `go generate ./internal/ai` using Node.

Cluster tests use an in-process Redis emulator and real loopback HTTP and
WebSocket connections. With Node and the frontend dependencies installed,
run the following to include two separate Go server processes.

```powershell
$env:GEOTURING_TEST_CLUSTER = "1"
go test -count=1 -v -run 'TestCluster|TestAtomicPairing|TestOwnerLoss' ./cmd/server ./internal/cluster ./internal/realtime
```

The test checks readiness during a coordinator outage. The browser plays a
full round across replicas, replaces a socket, recovers the result and rematches
with the other owner. The test kills that owner and checks that both players
can rematch on the survivor after the lease expires. Separate tests exercise
polling across replicas, queue recovery, AI fallback and lease loss.
Validate with the intended Redis service and load balancer before rollout.

Storage tests use an in-process Redis test server. For the PostgreSQL
integration test, put `initdb` and `pg_ctl` on PATH and run the following
from `backend-go/`. The test creates a disposable cluster on loopback with a
random password and port. It ignores the application's storage URLs.

```powershell
$env:GEOTURING_TEST_POSTGRES = "1"
go test -count=1 -v ./internal/store
```

The test covers transaction rollback and retry, Redis outages and reseeding,
older history rows, AI guesses and two writers saving 512 rounds for overlapping
sets of players. With the frontend dependency installed,
it also plays a full Socket.IO round, reconnects during a simulated lookup,
and checks private histories, admin snapshots and archive pagination.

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

## Load testing

Run from `backend-go/` on Windows or Linux. For the Node comparison, install
the existing backend dependencies with `npm ci` in `../backend/` first.
On Linux omit `.exe` and make sure `getconf` and `/proc` are available.

```powershell
go build -o ./bin/geoturing.exe ./cmd/server
go build -o ./bin/loadtest.exe ./cmd/loadtest
./bin/loadtest.exe -target node -games 128 -waves 4
./bin/loadtest.exe -target go -games 128 -waves 4
./bin/loadtest.exe -target cluster -games 128 -waves 4
```

Each invocation starts fresh loopback servers with isolated settings, a local
map fixture and, for two servers, an in-process Redis emulator. The driver
prints progress to stderr and a JSON report to stdout. A failed game, connection
or process sample fails the run. See the [workloads and results](../docs/qa/go-phase-10.md)
for larger bursts, pacing, resource accounting and limitations.

## Layout

```text
cmd/server/           Process entry point, logging, and OS signals
cmd/loadtest/         Loopback Socket.IO workloads and server resource sampling
internal/ai/          OpenRouter requests, persona, timing, and opponent decisions
internal/cluster/     Redis leases, matchmaking and session routing
internal/config/      Validated environment configuration
internal/game/        Round rules, events, player views, and simulations
internal/geo/         Reverse geocoding, bounded cache and provider throttling
internal/httpserver/  HTTP routes, CORS, and server lifecycle
internal/realtime/    Socket transport, matchmaking, player attachments and AI jobs
internal/session/     Game registry, serialized commands, timers, and cleanup
internal/store/       PostgreSQL history, batched writes, and Redis leaderboard
```

Keep Node available for comparison and rollback while validating Go on the
intended infrastructure.
