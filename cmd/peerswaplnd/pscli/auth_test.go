// Package main implements the pscli command-line client for peerswapd.
package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/elementsproject/peerswap/peerswaprpc"
	"google.golang.org/grpc"
)

type testServer struct {
	peerswaprpc.UnimplementedPeerSwapServer
}

func (testServer) ListActiveSwaps(
	context.Context, *peerswaprpc.ListSwapsRequest,
) (*peerswaprpc.ListSwapsResponse, error) {
	return &peerswaprpc.ListSwapsResponse{}, nil
}

func TestTokenFileSelection(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, peerswaprpc.AuthTokenFileName)
	token, err := peerswaprpc.LoadOrCreateAuthToken(path)
	if err != nil {
		t.Fatal(err)
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(peerswaprpc.AuthServerOptions(token)...)
	peerswaprpc.RegisterPeerSwapServer(server, testServer{})
	go server.Serve(listener) //nolint:errcheck // Stopped by the test.
	defer server.Stop()

	run := func(defaultDir string, flags ...string) error {
		args := []string{"pscli", "--rpchost", listener.Addr().String()}
		args = append(args, flags...)
		return newApp(defaultDir).Run(append(args, "listactiveswaps"))
	}
	const envName = "PEERSWAP_TOKENFILE"
	t.Setenv(envName, "")
	if err := os.Unsetenv(envName); err != nil {
		t.Fatal(err)
	}
	if err := run(dir); err != nil {
		t.Fatalf("default token: %v", err)
	}
	other := t.TempDir()
	if err := run(other); err == nil || !strings.Contains(err.Error(), "--tokenfile") {
		t.Fatalf("expected a hint for a missing token file, got %v", err)
	}
	t.Setenv(envName, path)
	if err := run(other); err != nil {
		t.Fatalf("environment variable: %v", err)
	}
	t.Setenv(envName, filepath.Join(other, "missing"))
	if err := run(other, "--tokenfile", path); err != nil {
		t.Fatalf("flag should override environment variable: %v", err)
	}
}
