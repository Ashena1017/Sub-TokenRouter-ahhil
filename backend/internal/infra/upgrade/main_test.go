package upgrade

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// main_test.go supplies a disposable serving process for supervisor tests.
// Fixture mode is enabled only by the test's private environment, and binds
// the ephemeral loopback port reserved by that test instead of application ports.

// TestMain dispatches fixture subprocesses before running the ordinary test suite.
// Ordinary test execution keeps the standard testing lifecycle. Fixture children
// use synthetic build metadata and never open application configuration or storage.
func TestMain(m *testing.M) {
	if os.Getenv("TR_UPGRADE_FIXTURE") == "1" {
		os.Exit(runFixtureServer())
	}
	if os.Getenv("TR_UPGRADE_PARENT") == "1" {
		Running = Build{Version: "0.6.7", Commit: "old", Protocol: 1, DataEpoch: 1}
		port, err := strconv.Atoi(os.Getenv("TR_FIXTURE_PORT"))
		if err != nil {
			os.Exit(30)
		}
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer cancel()
		if Supervise(ctx, port) != nil {
			os.Exit(31)
		}
		os.Exit(0)
	}
	m.Run()
}

// runFixtureServer serves readiness and records startup and graceful shutdown order.
// Its parent supplies an ephemeral listener address and private trace directory.
// Failure marker files model startup refusal and incomplete drain without external services.
func runFixtureServer() int {
	if _, err := os.Stat(os.Getenv("TR_FIXTURE_START_FAILURE")); err == nil {
		return 24
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	listener, err := net.Listen("tcp", os.Getenv("TR_FIXTURE_ADDRESS"))
	if err != nil {
		return 25
	}
	trace, err := os.OpenFile(os.Getenv("TR_FIXTURE_TRACE"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 26
	}
	defer func() { _ = trace.Close() }()
	build := os.Getenv("TR_FIXTURE_BUILD")
	_, _ = trace.WriteString("start:" + build + "\n")
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/__tokenrouter/ready" || r.Header.Get("X-Update-Token") != os.Getenv("TOKENROUTER_READY_TOKEN") {
			http.NotFound(w, r)
			return
		}
		// Holding readiness lets cancellation tests stop a live child before the
		// supervisor can accept it, independently of polling and scheduler timing.
		if _, err := os.Stat(filepath.Join(filepath.Dir(os.Getenv("TR_FIXTURE_TRACE")), "hold-ready")); err == nil {
			http.Error(w, "readiness held", http.StatusServiceUnavailable)
			return
		}
		var value Build
		if json.Unmarshal([]byte(build), &value) != nil {
			http.Error(w, "bad fixture", 500)
			return
		}
		_ = json.NewEncoder(w).Encode(value)
	})}
	go func() { _ = server.Serve(listener) }()
	<-ctx.Done()
	// A marker holds this synthetic drain open while the test probes exclusive
	// ownership after killing its parent; releasing it lets ordinary cleanup run.
	hold := filepath.Join(filepath.Dir(os.Getenv("TR_FIXTURE_TRACE")), "hold-drain")
	if _, err := os.Stat(hold); err == nil {
		_ = os.WriteFile(hold+"-started", nil, 0o600)
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(hold); os.IsNotExist(err) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	shutdown, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	_ = server.Shutdown(shutdown)
	_, _ = trace.WriteString("stop:" + build + "\n")
	if _, err := os.Stat(os.Getenv("TR_FIXTURE_DRAIN_FAILURE")); err == nil {
		return 23
	}
	return 0
}
