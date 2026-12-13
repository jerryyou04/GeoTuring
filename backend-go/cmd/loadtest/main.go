// Command loadtest runs complete, validated human rounds on isolated loopback
// servers. It accepts no target URLs or application credentials.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/alicebob/miniredis/v2"
)

const origin = "http://localhost:5173"

type settings struct {
	Target                                                 string
	Games, Waves, Messages, Warmup, ReconnectEvery, PaceMS int
}

func main() {
	var cfg settings
	flag.StringVar(&cfg.Target, "target", "go", "node, go or cluster (two Go servers)")
	flag.IntVar(&cfg.Games, "games", 64, "simultaneous games per wave")
	flag.IntVar(&cfg.Waves, "waves", 3, "measured waves")
	flag.IntVar(&cfg.Messages, "messages", 16, "alternating messages per game")
	flag.IntVar(&cfg.Warmup, "warmup", 8, "unmeasured games before the first wave")
	flag.IntVar(&cfg.ReconnectEvery, "reconnect-every", 10, "reconnect one seat every N games, 0 disables")
	flag.IntVar(&cfg.PaceMS, "pace-ms", 0, "delay between messages in a game")
	flag.Parse()
	if flag.NArg() != 0 || !slices.Contains([]string{"node", "go", "cluster"}, cfg.Target) ||
		cfg.Games < 1 || cfg.Games > 2000 || cfg.Waves < 1 || cfg.Waves > 100 || cfg.Messages < 4 || cfg.Messages > 256 ||
		cfg.Warmup < 0 || cfg.Warmup > 2000 || cfg.ReconnectEvery < 0 || cfg.PaceMS < 0 || cfg.PaceMS > 5000 || cfg.Messages*cfg.PaceMS > 110000 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, cfg)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type usage struct {
	seconds float64
	rss     uint64
}
type workers []*exec.Cmd

func (procs workers) measure() (usage, error) {
	var sum usage
	for _, p := range procs {
		u, err := sample(p.Process.Pid)
		if err != nil {
			return usage{}, err
		}
		sum.seconds += u.seconds
		sum.rss += u.rss
	}
	return sum, nil
}

// Node hard-codes its listen address. Restrict that one bind in this child
// without changing handlers, gameplay, the clock or the production source.
const nodeLauncher = `
const net = require("node:net");
const listen = net.Server.prototype.listen;
net.Server.prototype.listen = function(port,host,...args) {
  if (host!=="0.0.0.0") throw Error("unexpected bind");
  net.Server.prototype.listen=listen;
  return listen.call(this,port,"127.0.0.1",...args);
};
require(process.argv[1]);`

func freePort() (string, error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer l.Close()
	_, port, err := net.SplitHostPort(l.Addr().String())
	return port, err
}

func start(ctx context.Context, dir, target, fixture, redisURL, key string) (*exec.Cmd, string, error) {
	port, err := freePort()
	if err != nil {
		return nil, "", err
	}
	base := "http://127.0.0.1:" + port
	var cmd *exec.Cmd
	if target == "node" {
		entry, err := filepath.Abs("../backend/server.js")
		if err != nil {
			return nil, "", err
		}
		cmd = exec.CommandContext(ctx, "node", "-e", nodeLauncher, entry)
	} else {
		path, err := filepath.Abs("bin/geoturing")
		if err != nil {
			return nil, "", err
		}
		if runtime.GOOS == "windows" {
			path += ".exe"
		}
		cmd = exec.CommandContext(ctx, path)
	}
	// Never let dotenv discover the checkout's .env or inherit storage URLs.
	cmd.Dir = dir
	cmd.Env = []string{"GEOTURING_BIND_HOST=127.0.0.1", "PORT=" + port, "FRONTEND_URL=" + origin,
		"GEOCODING_BASE_URL=" + fixture, "GEOAPIFY_API_KEY=local-fixture", "NODE_ENV=production"}
	if target == "cluster" {
		cmd.Env = append(cmd.Env, "CLUSTER_REDIS_URL="+redisURL, "CLUSTER_ADVERTISE_URL="+base, "CLUSTER_SECRET="+key)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, "", err
	}
	client := http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: time.Second}
	defer client.CloseIdleConnections()
	for until := time.Now().Add(10 * time.Second); time.Now().Before(until) && ctx.Err() == nil; {
		req, _ := http.NewRequestWithContext(ctx, "GET", base+"/health", nil)
		res, err := client.Do(req)
		if err == nil {
			res.Body.Close()
			if res.StatusCode == 200 {
				return cmd, base, nil
			}
		}
		time.Sleep(75 * time.Millisecond)
	}
	halt(cmd)
	return nil, "", fmt.Errorf("%s failed to start on loopback", target)
}

func halt(cmd *exec.Cmd) {
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}

type report struct {
	Settings                                              settings
	OS                                                    string
	CPUs                                                  int
	Redis                                                 string
	Games, CrossServerGames                               int
	WallSeconds, GamesPerSecond, CPUSeconds, CPUMsPerGame float64
	BaselineMiB, PeakMiB, EndMiB                          float64
	LatencyMS                                             map[string]quantiles
	Waves                                                 []waveResult
}
type waveResult struct {
	Games                                int
	Seconds, CPUSeconds, RSSMiB, TurnP95 float64
}
type quantiles struct {
	N                  int
	P50, P95, P99, Max float64
}

func round(n float64) float64 { return math.Round(n*1000) / 1000 }
func mib(v uint64) float64    { return round(float64(v) / (1 << 20)) }
func summarize(xs []time.Duration) quantiles {
	if len(xs) == 0 {
		return quantiles{}
	}
	slices.Sort(xs)
	at := func(p int) float64 { return round(float64(xs[(len(xs)*p+99)/100-1]) / float64(time.Millisecond)) }
	return quantiles{len(xs), at(50), at(95), at(99), at(100)}
}

func run(ctx context.Context, cfg settings) error {
	dir, err := os.MkdirTemp("", "geoturing-load-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"results":[{"city":"Toronto","country":"Canada","country_code":"ca"}]}`)
	}))
	defer fixture.Close()
	result := report{Settings: cfg, OS: runtime.GOOS + "/" + runtime.GOARCH, CPUs: runtime.NumCPU(), LatencyMS: make(map[string]quantiles), Redis: "off"}
	count := 1
	var redisURL string
	if cfg.Target == "cluster" {
		count = 2
		r, err := miniredis.Run()
		if err != nil {
			return err
		}
		defer r.Close()
		clock, cancel := context.WithCancel(ctx)
		defer cancel()
		go advance(clock, r)
		redisURL = "redis://" + r.Addr()
		result.Redis = "miniredis"
	}
	var secret [32]byte
	rand.Read(secret[:])
	var procs workers
	var bases []string
	for range count {
		p, base, err := start(ctx, dir, cfg.Target, fixture.URL, redisURL, hex.EncodeToString(secret[:]))
		if err != nil {
			return err
		}
		defer halt(p)
		procs = append(procs, p)
		bases = append(bases, base)
	}
	if cfg.Warmup > 0 {
		if _, err := wave(ctx, bases, cfg, 0, cfg.Warmup); err != nil {
			return fmt.Errorf("warmup: %w", err)
		}
	}
	baseline, err := procs.measure()
	if err != nil {
		return err
	}
	result.BaselineMiB = mib(baseline.rss)
	measured := make(map[string][]time.Duration)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	var peak = baseline.rss
	prev := baseline
	start := time.Now()
	for i := 1; i <= cfg.Waves; i++ {
		begin := time.Now()
		done := make(chan error, 1)
		var batch *samples
		go func() { var e error; batch, e = wave(ctx, bases, cfg, i, cfg.Games); done <- e }()
		var u usage
	collect:
		for {
			select {
			case err := <-done:
				if err != nil {
					return fmt.Errorf("wave %d: %w", i, err)
				}
				break collect
			case <-ticker.C:
				u, err = procs.measure()
				if err != nil {
					return fmt.Errorf("sampling servers: %w", err)
				}
				peak = max(peak, u.rss)
			}
		}
		u, err = procs.measure()
		if err != nil {
			return err
		}
		peak = max(peak, u.rss)
		result.Games += cfg.Games
		result.CrossServerGames += batch.cross
		for k, v := range batch.times {
			measured[k] = append(measured[k], v...)
		}
		w := waveResult{cfg.Games, round(time.Since(begin).Seconds()), round(u.seconds - prev.seconds), mib(u.rss), summarize(batch.times["turn"]).P95}
		result.Waves = append(result.Waves, w)
		fmt.Fprintf(os.Stderr, "%s wave %d: %d games in %.2fs, turn p95 %.2fms, RSS %.1f MiB\n", cfg.Target, i, cfg.Games, w.Seconds, w.TurnP95, w.RSSMiB)
		prev = u
	}
	elapsed := time.Since(start).Seconds()
	if len(measured["turn"]) != result.Games*cfg.Messages || len(measured["reveal"]) != result.Games {
		return errors.New("incomplete rounds")
	}
	result.WallSeconds = round(elapsed)
	result.GamesPerSecond = round(float64(result.Games) / elapsed)
	result.CPUSeconds = round(prev.seconds - baseline.seconds)
	result.CPUMsPerGame = round((prev.seconds - baseline.seconds) * 1000 / float64(result.Games))
	result.PeakMiB = mib(peak)
	result.EndMiB = mib(prev.rss)
	for k, v := range measured {
		result.LatencyMS[k] = summarize(v)
	}
	out := json.NewEncoder(os.Stdout)
	out.SetIndent("", "  ")
	return out.Encode(result)
}

// miniredis requires an explicit clock advance for expiring keys.
func advance(ctx context.Context, r *miniredis.Miniredis) {
	last := time.Now()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			r.FastForward(now.Sub(last))
			last = now
		}
	}
}
