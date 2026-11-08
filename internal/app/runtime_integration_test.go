package app

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/coder/websocket"
)

// Isolated runtime tests copy the test executable into the fixture runtime.
// Explicit helper mode dispatches it as a manager or local mock app-server;
// normal invocations still run the test suite without connecting to a provider.
func TestMain(m *testing.M) {
	if os.Getenv("CODEX_BG_RUNTIME_INTEGRATION_HELPER") == "1" {
		if filepath.Base(os.Args[0]) == "codex-fixture" {
			os.Exit(runtimeMockCodexMain())
		}
		if len(os.Args) > 1 && os.Args[1] == "--home" {
			os.Exit(runtimeManagerMain())
		}
	}
	os.Exit(m.Run())
}

func runtimeManagerMain() int {
	var home, root string
	for i := 1; i+1 < len(os.Args); i++ {
		switch os.Args[i] {
		case "--home":
			home = os.Args[i+1]
		case "--runtime":
			root = os.Args[i+1]
		}
	}
	a, err := New(home, "", root)
	if err != nil {
		return 41
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if os.Args[len(os.Args)-1] != "serve" {
		return 42
	}
	if err = a.Serve(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 43
	}
	return 0
}

func runtimeMockCodexMain() int {
	args := os.Args[1:]
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println("codex-cli 0.163.0")
		return 0
	}
	if len(args) == 2 && args[0] == "app-server" && args[1] == "--help" {
		fmt.Println(contractHelp)
		return 0
	}
	if len(args) >= 2 && args[0] == "-c" && args[1] == "features.code_mode_host=true" {
		args = args[2:]
	}
	if len(args) > 0 && args[len(args)-1] == "--analytics-default-enabled" {
		args = args[:len(args)-1]
	}
	if len(args) != 3 || args[0] != "app-server" || args[1] != "--listen" || !strings.HasPrefix(args[2], "unix://") {
		return 44
	}
	listener, err := net.Listen("unix", strings.TrimPrefix(args[2], "unix://"))
	if err != nil {
		return 45
	}
	defer listener.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		runtimeResponder("idle")(r.Context(), conn)
	})}
	go func() { <-ctx.Done(); _ = server.Close() }()
	_ = server.Serve(listener)
	return 0
}
