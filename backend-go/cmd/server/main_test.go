package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	r := miniredis.RunT(t)
	var secret [32]byte
	rand.Read(secret[:])
	start := func() string {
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
		t.Cleanup(func() { _ = proc.Process.Kill(); _ = proc.Wait() })
		for until := time.Now().Add(8 * time.Second); time.Now().Before(until); {
			req, err := http.NewRequestWithContext(ctx, "GET", endpoint+"/health", nil)
			if err != nil {
				t.Fatal(err)
			}
			if res, err := http.DefaultClient.Do(req); err == nil {
				res.Body.Close()
				if res.StatusCode == 200 {
					return endpoint
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("replica did not start")
		return ""
	}
	a, b := start(), start()
	cmd := exec.CommandContext(ctx, "node", "../../internal/realtime/testdata/browser.cjs", a, "http://localhost:5173", "cluster", b)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	t.Log(string(out))
}
