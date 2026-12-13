package store_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/config"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/geo"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/httpserver"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/realtime"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/session"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/store"
)

// Explicit opt-in because this starts local PostgreSQL binaries. Every run
// creates a fresh cluster and never reads the application's DATABASE_URL.
func postgres(t *testing.T) string {
	t.Helper()
	if os.Getenv("GEOTURING_TEST_POSTGRES") != "1" {
		t.Skip("set GEOTURING_TEST_POSTGRES=1 to start a disposable local cluster")
	}
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	log := filepath.Join(dir, "postgres.log")
	pwfile := filepath.Join(dir, "password")
	var key [24]byte
	rand.Read(key[:])
	password := hex.EncodeToString(key[:])
	if err := os.WriteFile(pwfile, []byte(password+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(command string, args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, command, args...)
		// pg_ctl can pass its output handles to the running server on Windows.
		// Write directly to a file so the test never waits for an inherited pipe.
		file, err := os.CreateTemp(dir, "tool-*.log")
		if err != nil {
			return err
		}
		cmd.Stdout, cmd.Stderr = file, file
		err = cmd.Run()
		file.Close()
		if err != nil {
			out, _ := os.ReadFile(file.Name())
			details, _ := os.ReadFile(log)
			return fmt.Errorf("%s: %w\n%s\n%s", command, err, out, details)
		}
		return nil
	}
	if err := run("initdb", "-D", data, "-U", "geotest", "-E", "UTF8", "--no-locale", "--no-sync", "-A", "scram-sha-256", "--pwfile", pwfile); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	flags := fmt.Sprintf("-F -h 127.0.0.1 -p %d -c unix_socket_directories=", port)
	t.Cleanup(func() {
		if _, err := os.Stat(filepath.Join(data, "postmaster.pid")); os.IsNotExist(err) {
			return
		}
		if err := run("pg_ctl", "-D", data, "-w", "-t", "20", "-m", "fast", "stop"); err != nil {
			t.Error(err)
		}
	})
	if err := run("pg_ctl", "-D", data, "-l", log, "-o", flags, "-w", "-t", "20", "start"); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("postgres://geotest:%s@127.0.0.1:%d/postgres?sslmode=disable", password, port)
}

func open(t *testing.T, db, redis string, limit int) *store.Store {
	t.Helper()
	env := map[string]string{"DATABASE_URL": db, "REDIS_URL": redis}
	s, err := store.Open(t.Context(), func(k string) string { return env[k] }, limit, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func closeStore(t *testing.T, s *store.Store) {
	t.Helper()
	if err := s.Close(5 * time.Second); err != nil {
		t.Error(err)
	}
}

func TestPostgres(t *testing.T) {
	url := postgres(t)
	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	r := miniredis.RunT(t)
	redisURL := "redis://" + r.Addr()
	s := open(t, url, redisURL, 16)
	if !s.Ready(t.Context()) {
		t.Fatal("history database unavailable on startup")
	}
	t.Run("AI", func(t *testing.T) {
		testAIRound(t, s, r)
	})
	t.Run("browser", func(t *testing.T) {
		testBrowserRound(t, s)
	})
	t.Run("rollback", func(t *testing.T) {
		// Sequence increments survive rollbacks, so the test can observe a
		// real failed insert without guessing when the writer ran.
		_, err := conn.Exec(t.Context(), `CREATE SEQUENCE attempts;
			ALTER TABLE game_history ADD CONSTRAINT exercise_failure
			CHECK (CASE WHEN player_id='rollback-b' THEN nextval('attempts')<0 ELSE true END)`)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Exec(context.Background(), "ALTER TABLE game_history DROP CONSTRAINT IF EXISTS exercise_failure")
		match := session.Round{PlayedAt: time.Now()}
		for _, id := range []game.PlayerID{"rollback-a", "rollback-b"} {
			v := game.View{State: game.State{GameID: "rollback"}, Result: &game.Result{
				Actual: game.Reveal{Kind: game.Human}, Score: game.Score{Type: game.LocationRound},
			}}
			match.Players = append(match.Players, session.PlayerResult{Player: id, View: v})
		}
		if !s.Reserve() {
			t.Fatal("no room for game")
		}
		s.Finish(match)
		eventually(t, func() bool {
			var failed bool
			if err := conn.QueryRow(t.Context(), "SELECT is_called FROM attempts").Scan(&failed); err != nil {
				t.Fatal(err)
			}
			return failed
		})
		count := func() int {
			var n int
			if err := conn.QueryRow(t.Context(), "SELECT count(*) FROM game_history WHERE session_id='rollback'").Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		if count() != 0 {
			t.Fatal("committed half a game")
		}
		if _, err := conn.Exec(t.Context(), "ALTER TABLE game_history DROP CONSTRAINT exercise_failure"); err != nil {
			t.Fatal(err)
		}
		eventually(t, func() bool { return count() == 2 })
	})
	t.Run("legacy", func(t *testing.T) {
		_, err := conn.Exec(t.Context(), `INSERT INTO game_history(
			player_id,session_id,played_at,opponent_type,correct_identity,read_earned,
			read_possible,round_type,round_earned,round_possible,guess_place)
			SELECT 'old-player', n::text, now()+n*interval '1 second','Human',true,1,
			1,'location',0.7,1,'{"label":"  Toronto    CA  ","locality":"Toronto","countryCode":"ca","private":1}'::jsonb
			FROM generate_series(1,101) n`)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := s.History(t.Context(), "old-player")
		if err != nil || len(rows) != 100 {
			t.Fatalf("legacy history: %d %v", len(rows), err)
		}
		e := rows[0]
		if e.SessionID != "101" || rows[99].SessionID != "2" || e.GuessPlace == nil || e.GuessPlace.Label != "Toronto CA" ||
			e.GuessPlace.City != "Toronto" || e.GuessPlace.CountryCode != "CA" || e.RoundEarned != .7 || e.ActualLocation != nil ||
			e.Transcript == nil || len(e.Transcript) != 0 || e.OpponentCorrectIdentity != nil || e.DistanceKM != nil {
			t.Fatal(e)
		}
	})
	t.Run("two writers", func(t *testing.T) {
		// Replicas finish overlapping sets of players. Both take PostgreSQL
		// snapshots to update the shared leaderboard, possibly out of order.
		const rounds = 512
		writers := [2]*store.Store{open(t, url, redisURL, rounds), open(t, url, redisURL, rounds)}
		for _, writer := range writers {
			defer closeStore(t, writer)
		}
		for i := range rounds {
			round := session.Round{PlayedAt: time.Now()}
			for seat := range 2 {
				id := game.PlayerID(fmt.Sprintf("pressure-%d-%02d", seat, (i/2)%16))
				v := game.View{
					State:  game.State{GameID: fmt.Sprintf("pressure-%d", i)},
					Result: &game.Result{Actual: game.Reveal{Kind: game.Human}, Score: game.Score{Type: game.LocationRound, Read: 1}},
				}
				round.Players = append(round.Players, session.PlayerResult{Player: id, View: v})
			}
			writer := writers[i%2]
			if !writer.Reserve() {
				t.Fatal("unexpected capacity error")
			}
			writer.Finish(round)
		}
		eventually(t, func() bool {
			var complete int
			err := conn.QueryRow(t.Context(), `SELECT count(*) FROM (
				SELECT session_id FROM game_history WHERE session_id LIKE 'pressure-%'
				GROUP BY session_id HAVING count(DISTINCT player_id)=2
			) finished`).Scan(&complete)
			if err != nil {
				t.Fatal(err)
			}
			if complete != rounds {
				return false
			}
			for seat := range 2 {
				for i := range 16 {
					id := fmt.Sprintf("pressure-%d-%02d", seat, i)
					count, err := r.ZScore("lb:games", id)
					if err != nil || count != 32 || r.HGet("lb:read", id) != "32" {
						return false
					}
				}
			}
			return true
		})
	})
	// Block inserts briefly. All 16 already admitted rounds must be able
	// to enqueue, and a seventeenth must wait for capacity to be released.
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), "LOCK TABLE game_history IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	for i := range 16 {
		if !s.Reserve() {
			t.Fatalf("lost slot %d", i)
		}
		v := game.View{
			State:  game.State{GameID: fmt.Sprintf("batch-%d", i)},
			Result: &game.Result{Actual: game.Reveal{Kind: game.AI, Model: game.Claude}, Score: game.Score{Type: game.ModelRound}},
		}
		s.Finish(session.Round{PlayedAt: time.Now(), Players: []session.PlayerResult{{Player: "batch-player", View: v}}})
	}
	if s.Reserve() {
		t.Fatal("exceeded pending write limit")
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	closeStore(t, s)
	if s.Ready(t.Context()) {
		t.Fatal("closed history pool reported ready")
	}
	var committed int
	if err := conn.QueryRow(t.Context(), "SELECT count(*) FROM game_history WHERE player_id='batch-player'").Scan(&committed); err != nil || committed != 16 {
		t.Fatalf("shutdown committed %d of 16 rounds: %v", committed, err)
	}
	r.FlushAll()
	r.HSet("lb:names", "old-player", "Toronto")
	reopened := open(t, url, redisURL, 16)
	defer closeStore(t, reopened)
	eventually(t, func() bool {
		p, err := reopened.Leaderboard(t.Context(), 1, 1)
		return err == nil && len(p.Players) == 1 && p.Players[0].Name == "Toronto" && p.Players[0].Games == 101 && p.Players[0].ReadAccuracy == 1
	})
}

func eventually(t *testing.T, check func() bool) {
	t.Helper()
	until := time.Now().Add(6 * time.Second)
	for !check() {
		if time.Now().After(until) {
			t.Fatal("timed out waiting for persistence")
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func places(t *testing.T, release <-chan struct{}) *geo.Resolver {
	t.Helper()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Get("lat") != "43.7" || q.Get("lon") != "-79.3" {
			t.Error("unexpected lookup")
		}
		if release != nil {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		fmt.Fprint(w, `{"address":{"city":"Toronto","state":"Ontario","country":"Canada","country_code":"ca"}}`)
	}))
	t.Cleanup(provider.Close)
	env := map[string]string{"GEOCODING_BASE_URL": provider.URL, "GEOCODING_TIMEOUT_MS": "10000"}
	resolver := geo.New(func(k string) string { return env[k] })
	t.Cleanup(resolver.Close)
	return resolver
}

func testAIRound(t *testing.T, s *store.Store, r *miniredis.Miniredis) {
	m, err := session.NewManagerWithServices(10, time.Minute, s.Recorder(), places(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	const id = "player-AI"
	rules := game.DefaultRules()
	rules.Countdown = 0
	rules.MinMessagesPerSide = 1
	g, err := m.Create(game.Setup{ID: "botmatch", First: id, Rules: rules, Players: [2]game.Player{
		{ID: id, Kind: game.Human, Location: &game.Location{Pin: game.Pin{Lat: 43.66, Lng: -79.35}}},
		{ID: "ai", Kind: game.AI, Model: game.Claude},
	}})
	if err != nil {
		t.Fatal(err)
	}
	apply := func(cmd game.Command) {
		t.Helper()
		if err := g.Apply(t.Context(), cmd); err != nil {
			t.Fatal(err)
		}
	}
	apply(game.SendMessage{Player: id, ClientID: "my-id", Text: "a\x00b"})
	apply(game.AIReply{Turn: 2, Text: "hey"})
	apply(game.LockChat{Player: id})
	apply(game.SubmitGuess{Player: id, Guess: game.Guess{Identity: game.AI, Model: game.Claude}})
	if rows, err := s.History(t.Context(), id); err != nil || len(rows) != 0 {
		t.Fatal("persisted a pending result")
	}
	r.SetError("ERR offline")
	apply(game.AIGuess{Guess: game.Guess{Identity: game.Human, Pin: &game.Pin{Lat: 43.7, Lng: -79.3}}, Explanation: "Local clues"})
	v, err := g.View(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	var entry store.Entry
	eventually(t, func() bool {
		rows, err := s.History(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 {
			return false
		}
		entry = rows[0]
		return true
	})
	// Replay only after the automatically recorded result is visible, so
	// this test would still catch an owner that skipped the initial save.
	if !s.Reserve() {
		t.Fatal("missing storage capacity")
	}
	s.Finish(session.Round{PlayedAt: time.Now(), Players: []session.PlayerResult{{Player: id, View: v}}})
	r.SetError("")
	if entry.ModelFamily == nil || *entry.ModelFamily != "Claude" || entry.RoundEarned != 1 || entry.OpponentExplanation == nil ||
		*entry.OpponentExplanation != "Local clues" || entry.OpponentDistanceKM == nil || *entry.OpponentDistanceKM != 0 ||
		entry.GuessPlace != nil || entry.OpponentGuessPlace == nil || entry.OpponentGuessPlace.City != "Toronto" ||
		entry.ActualLocation != nil || entry.OpponentActualLocation.Lat != 43.7 || len(entry.Transcript) != 2 || entry.Transcript[0].Text != "a�b" {
		t.Fatalf("bad AI history: %+v", entry)
	}
	eventually(t, func() bool {
		count, err := r.ZScore("lb:games", id)
		return err == nil && count == 1 && r.HGet("lb:read", id) == "1"
	})
}

func testBrowserRound(t *testing.T, s *store.Store) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	probe := exec.CommandContext(ctx, node, "-e", "require.resolve('socket.io-client')")
	probe.Dir = "../../../frontend"
	if probe.Run() != nil {
		t.Skip("install frontend dependencies for the browser test")
	}
	release := make(chan struct{})
	m, err := session.NewManagerWithServices(10, time.Minute, s.Recorder(), places(t, release))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	const origin = "http://localhost:5173"
	t.Setenv("ADMIN_URL", "test-console")
	t.Setenv("ADMIN_PASSWORD", "fixture")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.FrontendOrigin = origin
	socket := realtime.New(origin, 12, m, realtime.AIOptions{}, true)
	handler := httpserver.New(cfg, socket, s).Handler
	mux := http.NewServeMux()
	mux.Handle("/", handler)
	mux.HandleFunc("POST /release", func(w http.ResponseWriter, r *http.Request) { close(release) })
	h := httptest.NewServer(mux)
	defer h.Close()
	defer socket.Close()
	if out, err := exec.CommandContext(ctx, node, "../realtime/testdata/browser.cjs", h.URL, origin, "archive").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	var sessionID string
	for _, id := range []string{"player-A", "player-B"} {
		var row map[string]any
		eventually(t, func() bool {
			resp := api(t, handler, "/api/history?playerId="+id, "", 200)
			games := resp["games"].([]any)
			if len(games) != 1 {
				return false
			}
			row = games[0].(map[string]any)
			return true
		})
		if sessionID == "" {
			sessionID = row["sessionId"].(string)
		}
		if row["sessionId"] != sessionID || row["messageCount"] != 4. || row["playerId"] != nil || row["opponentType"] != "Human" ||
			row["correctIdentity"] == row["opponentCorrectIdentity"] {
			t.Fatal(row)
		}
		own, other := row["guessPlace"], row["opponentGuessPlace"]
		if row["identityGuess"] != "Human" {
			own, other = other, own
		}
		if other != nil || own == nil || own.(map[string]any)["label"] != "Toronto, Ontario, Canada" {
			t.Fatal(row)
		}
		for _, item := range row["transcript"].([]any) {
			msg := item.(map[string]any)
			if (msg["author"] == "player") != (msg["clientMessageId"] != nil) {
				t.Fatalf("leaked private message ID: %v", msg)
			}
		}
	}
}
