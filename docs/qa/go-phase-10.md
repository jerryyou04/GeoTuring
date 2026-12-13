# Go backend performance and rollout decision

December 13, 2026 · [Run the benchmark](../../backend-go/README.md#load-testing) · [21 run reports, JSON Lines](go-phase-10.jsonl)

**Stage one Go server first. Keep Node in production.** At 128 simultaneous
games, one Go server used 58% less peak memory and reduced 95th-percentile
turn time by 41% against Node. It completed 19% more games per second with
15% less server CPU time per game. A second Go process on this machine added
substantial matchmaking delay and did little for throughput.

## Player experience

All times are milliseconds. A turn ends when the sender has the acknowledgement,
the partner has the message and both have their updated turns. Queue time ends
at session creation, before the 1.8-second countdown. Reconnect includes closing
one socket, connecting again, recovering the transcript and getting the next turn.
Reveal covers both guesses, both private results and the later opponent update.

| Games at once | Server | Turn p95 | Turn p99 | Queue p95 | Reconnect p95 | Reveal p95 |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| 64 paced | Node | 4.3 | 8.4 | 48.6 | 10.8 | 13.6 |
| 64 paced | Go | 3.1 | 6.3 | 6.6 | 5.9 | 2.8 |
| 64 paced | Two Go | 1.2 | 4.9 | 115.6 | 6.0 | 6.2 |
| 128 burst | Node | 34.9 | 81.7 | 45.2 | 142.1 | 43.9 |
| 128 burst | Go | 20.6 | 43.3 | 7.9 | 85.6 | 21.0 |
| 128 burst | Two Go | 19.9 | 34.3 | 163.1 | 116.3 | 37.9 |
| 512 burst | Node | 104.7 | 133.4 | 235.6 | 298.2 | 170.5 |
| 512 burst | Go | 96.7 | 122.3 | 27.6 | 175.2 | 76.0 |
| 512 burst | Two Go | 82.3 | 122.3 | 485.4 | 267.9 | 178.4 |

The 128-game turn p95 ranged from 19.5 to 22.0 ms for Go and 26.7 to
58.8 ms for Node. At 512 games (1,024 players), the ranges overlapped
substantially. Go recorded 150.9, 96.7 and 70.5 ms across three runs, while
Node recorded 104.7, 96.9 and 236.1 ms. Go finished the wave faster every
time, but Node delivered better p95 turn latency in the first run. Sample
more bursts on separate hosts before relying on the tail difference.

## Throughput and server cost

| Games at once | Server | Games/s | CPU ms/game | Peak MiB | Wall seconds |
| --- | --- | ---: | ---: | ---: | ---: |
| 64 paced | Node | 10.8 | 7.30 | 120.2 | 65.47 |
| 64 paced | Go | 10.9 | 6.95 | 44.2 | 64.51 |
| 64 paced | Two Go | 10.9 | 9.23 | 82.2 | 64.83 |
| 128 burst | Node | 52.9 | 6.13 | 135.9 | 9.68 |
| 128 burst | Go | 62.8 | 5.19 | 56.9 | 8.15 |
| 128 burst | Two Go | 62.5 | 7.36 | 102.2 | 8.19 |
| 512 burst | Node | 122.8 | 5.74 | 148.4 | 4.17 |
| 512 burst | Go | 190.5 | 5.34 | 117.9 | 2.69 |
| 512 burst | Two Go | 178.1 | 7.32 | 179.0 | 2.88 |

The paced test ran past the default 30-second result retention window.
Pacing dominated throughput. In the last five waves, one Go process finished
each wave at 42–44 MiB. A minute of traffic cannot establish long-term memory
stability. Burst rates include connecting, matchmaking, countdown, play and
teardown. They describe these waves and do not establish a player limit.

In the two-process setup, 1,626 of 3,776 games started with the players on
different servers. The rest matched locally. Cluster matchmaking includes
Redis scripts and an 80 ms check for waiting clients. The emulator, pairing
mix, extra sockets and shared CPU all affect these results. The test demonstrates
cross-server gameplay. Measuring scale-out efficiency requires separate hosts
and real Redis.

## Reproduce the comparison

Use the [load driver](../../backend-go/cmd/loadtest/) on the Phase 10 revision.
Node ran the unchanged `backend/server.js` with its listener bound to loopback
by the launcher. The Go builds used the same game path throughout. The new
readiness route was idle during timed runs. All targets used fresh processes
on one Windows x64 machine with an i7-9700K, eight logical CPUs, 32 GiB RAM,
Node 24.9.0 and Go 1.27.5.

Run one target at a time with `-target node`, `-target go` or `-target cluster`.
All runs used `-warmup 8 -messages 16 -reconnect-every 10`.

| Profile | Additional arguments | Target order by repetition |
| --- | --- | --- |
| 64 paced | `-games 64 -waves 11 -pace-ms 250` | cluster/node/go |
| 128 burst | `-games 128 -waves 4` | node/go/cluster, go/cluster/node, cluster/node/go |
| 512 burst | `-games 512 -waves 1` | go/node/cluster, node/cluster/go, cluster/go/node |

- Eight warmup games ran before measurement. Their retained results can
  contribute to memory. Each measured wave opens two WebSockets per game,
  with up to 32 concurrent handshakes. All players then join together. The
  production matchmaker chooses pairs. Each pair alternates 16 messages,
  adding 250 ms before each send only in the paced profile.
- Halfway through chat, one seat in games 0, 10, 20 and so on in each wave
  reconnects. In cluster mode it switches entry servers. The driver checks
  the recovered transcript length, retry ID privacy, turn updates, delivery,
  score, early guess privacy and final reveal. It stops on failure.
- The completed reports contain **11,328 games, 181,248 turns and 1,167
  reconnects**. One additional 128-game Node attempt ended with Windows
  client socket error 10048. It yielded no report and was repeated in full.
  Let local ports recycle between large runs if the driver runs out of sockets.
- Each JSON line contains one driver report with a run name added. Percentiles
  use nearest rank across the entire run. Tables show the median of each
  statistic across the three burst runs, and a single result per paced target.
  Small local durations can fall below clock resolution and appear as zero.
- CPU includes user and kernel time after warmup. Peak memory uses the
  highest combined process working set sampled every 100 ms and at wave
  boundaries. Short peaks can be missed. Two Go workers are summed. Driver,
  Redis emulator and fixture costs are excluded from process counters but
  share the same hardware.
- The driver uses Engine.IO 4 and Socket.IO frames over loopback WebSockets
  and a repeated Toronto pin with a cached local map response. There is no
  public network, load balancer, AI, history or leaderboard in the timings.
  Two Go processes share a local miniredis coordinator. Its clock advances
  every 100 ms. Storage and browser compatibility were exercised separately.

## Failure and persistence checks

The [integration test commands](../../backend-go/README.md#verify-and-build)
enable these checks with disposable services.

- With coordinator commands failing, `/ready` returned 503 and `/health`
  stayed at 200. Readiness recovered after the fault cleared. With PostgreSQL
  configured, the store probe passed on startup and failed on a closed pool.
- The frontend's Socket.IO client played across two processes with WebSocket
  and polling, recovered a result, then started a rematch. Killing the owner
  lost that game. After advancing the coordinator past the 15-second lease,
  both resume attempts returned `not_found` and the players could match again
  on the survivor. **There is no live transfer of in-memory games.**
- Two independent writers committed 512 human games to disposable PostgreSQL.
  All 1,024 player rows were present. The emulated Redis leaderboard converged
  to 32 games and 32 correct reads for each of 32 players. The suite also
  exercised rollback, retry, older rows, a blocked writer and shutdown.

## Staging, cutover and rollback

1. Start one Go server in an isolated staging environment with dedicated
   PostgreSQL and leaderboard Redis. Review the additive schema applied on
   startup. Use the staging web origin for `FRONTEND_URL` and point both
   `NEXT_PUBLIC_API_URL` and `NEXT_PUBLIC_SOCKET_URL` at the staging backend.
   Use `/health` for liveness and `/ready` for traffic admission.
2. Exercise browser polling, WebSockets, reconnects, AI fallback, lookup
   failures, history, rankings and admin views through the intended proxy.
   Check provider timeouts and limits independently. Run a longer mixed
   workload from another host with realistic think times and cold caches.
   Compare p95 and p99 times with Node at the same offered load, track
   errors and memory over multiple retention windows, and reconcile saved
   games with rankings. Investigate any missing or duplicated results.
3. Before enabling replicas, repeat on separate machines with a dedicated
   real Redis coordinator. Keep `/socket.io/cluster/` private. Repeat the
   outage and owner-loss drills, including clients routed through the load
   balancer. Decide whether losing an owner's active games is acceptable.
4. Rehearse switching back to the current Node build against a staging copy
   of the migrated schema. For a future cutover, pause new matchmaking first
   while leaving existing sockets, polling and recovery routed to the original
   process. Confirm queues and rooms have drained, the result retention
   window has passed and history writes have committed. Switch HTTP and
   Socket.IO together. Avoid simultaneous Node and Go writers.
5. If readiness, recovery, latency or persistence regresses, pause new joins
   and drain Go the same way when possible. Route both endpoints back to
   Node, verify a full game and reconcile history and leaderboard totals.
   Preserve committed data. An emergency stop can lose active rounds and
   outstanding writes. Changing the route alone cannot recover them.
