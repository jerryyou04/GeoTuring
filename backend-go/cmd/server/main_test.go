package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

// Run two independent server processes, including production startup and
// environment parsing. Only the disposable Redis coordinator is shared.
func TestClusterProcesses(t *testing.T) {
	if os.Getenv("GEOTURING_CHILD") == "1" {
		if err := run("127.0.0.1"); err != nil {
			t.Fatal(err)
		}
		return
	}
	if os.Getenv("GEOTURING_TEST_CLUSTER") != "1" {
		t.Skip("set GEOTURING_TEST_CLUSTER=1 to run the two-process browser test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	r := miniredis.RunT(t)
	var secret [32]byte
	rand.Read(secret[:])
	start := func() (string, *exec.Cmd) {
		t.Helper()
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := listener.Addr().String()
		_, port, _ := net.SplitHostPort(addr)
		endpoint := "http://" + addr
		listener.Close()
		proc := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestClusterProcesses$")
		// Never inherit application credentials or storage URLs from the caller.
		proc.Env = []string{"GEOTURING_CHILD=1", "PORT=" + port, "GEOCODING_ENABLED=false", "ADMIN_URL=test-console", "ADMIN_PASSWORD=fixture",
			"CLUSTER_REDIS_URL=redis://" + r.Addr(), "CLUSTER_ADVERTISE_URL=" + endpoint, "CLUSTER_SECRET=" + hex.EncodeToString(secret[:])}
		if err := proc.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if proc.ProcessState == nil {
				_ = proc.Process.Kill()
				_ = proc.Wait()
			}
		})
		for until := time.Now().Add(8 * time.Second); time.Now().Before(until); {
			req, err := http.NewRequestWithContext(ctx, "GET", endpoint+"/ready", nil)
			if err != nil {
				t.Fatal(err)
			}
			if res, err := http.DefaultClient.Do(req); err == nil {
				res.Body.Close()
				if res.StatusCode == 200 {
					return endpoint, proc
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("replica did not start")
		return "", nil
	}
	a, owner := start()
	b, _ := start()
	probe := func(path string, code int, body string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "GET", b+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != code || string(raw) != body+"\n" {
			t.Fatalf("%s: %d %q (%v)", path, resp.StatusCode, raw, err)
		}
	}
	r.SetError("ERR coordinator unavailable")
	probe("/ready", 503, `{"ready":false}`)
	probe("/health", 200, `{"ok":true}`)
	r.SetError("")
	probe("/ready", 200, `{"ready":true}`)
	browser := func(left, scenario, right string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "node", "../../internal/realtime/testdata/browser.cjs", left, "http://localhost:5173", scenario, right)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v %s", err, out)
		}
		t.Log(string(out))
	}
	browser(a, "cluster", b)
	// The second game was just created on A. Crash that process without a
	// graceful unregister. Advance the emulator's TTLs alongside real time
	// while the surviving process renews its lease independently.
	if err := owner.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = owner.Wait()
	for range 16 {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Second):
			r.FastForward(time.Second)
		}
	}
	probe("/ready", 200, `{"ready":true}`)
	browser(b, "afterCrash", b)
}
