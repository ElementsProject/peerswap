package peerswaprpc

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gateway "github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

type countingServer struct {
	UnimplementedPeerSwapServer
	calls atomic.Int32
}

func (s *countingServer) AddPeer(context.Context, *AddPeerRequest) (*Policy, error) {
	s.calls.Add(1)
	return &Policy{}, nil
}

func startAuthServer(t *testing.T, token string) (*countingServer, string) {
	t.Helper()
	var lc net.ListenConfig
	listener, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &countingServer{}
	grpcServer := grpc.NewServer(AuthServerOptions(token)...)
	RegisterPeerSwapServer(grpcServer, server)
	go grpcServer.Serve(listener) //nolint:errcheck // Ends with the test.
	t.Cleanup(grpcServer.Stop)
	return server, listener.Addr().String()
}

func newToken(t *testing.T) string {
	t.Helper()
	token, err := LoadOrCreateAuthToken(filepath.Join(t.TempDir(), AuthTokenFileName))
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestGRPCRequiresToken(t *testing.T) {
	token := newToken(t)
	server, address := startAuthServer(t, token)
	call := func(opts ...grpc.DialOption) codes.Code {
		conn, err := grpc.Dial(address, append(opts, grpc.WithTransportCredentials(insecure.NewCredentials()))...)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close() //nolint:errcheck // The RPC result is checked separately.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err = NewPeerSwapClient(conn).AddPeer(ctx, &AddPeerRequest{})
		return status.Code(err)
	}
	if got := call(); got != codes.Unauthenticated {
		t.Fatalf("missing token returned %v", got)
	}
	for _, value := range []string{"", newToken(t)} {
		if got := call(grpc.WithPerRPCCredentials(NewAuthCredentials(value))); got != codes.Unauthenticated {
			t.Fatalf("invalid token returned %v", got)
		}
	}
	if got := call(grpc.WithPerRPCCredentials(NewAuthCredentials(token))); got != codes.OK || server.calls.Load() != 1 {
		t.Fatalf("got %v, want only authenticated request to reach handler", got)
	}

	_, address = startAuthServer(t, "")
	if got := call(grpc.WithPerRPCCredentials(NewAuthCredentials(""))); got != codes.Unauthenticated {
		t.Fatalf("empty server token returned %v", got)
	}
}

func TestRESTRequiresToken(t *testing.T) {
	token := newToken(t)
	server, address := startAuthServer(t, token)
	mux := gateway.NewServeMux()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := []grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}
	if err := RegisterPeerSwapHandlerFromEndpoint(ctx, mux, address, opts); err != nil {
		t.Fatal(err)
	}
	post := func(header string) int {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/policy/peer/add", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		return resp.Code
	}
	for _, header := range []string{"", token, "Bearer", "Basic " + token, "Bearer " + newToken(t)} {
		if got := post(header); got != http.StatusUnauthorized {
			t.Fatalf("invalid credentials returned HTTP %d", got)
		}
	}
	if got := post("Bearer " + token); got != http.StatusOK || server.calls.Load() != 1 {
		t.Fatalf("got HTTP %d, want only authenticated request to reach handler", got)
	}
}

func TestAuthTokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), AuthTokenFileName)
	if _, err := ReadAuthToken(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing token file returned %v", err)
	}
	token, err := LoadOrCreateAuthToken(path)
	if err != nil || len(token) != 2*authTokenBytes {
		t.Fatalf("token generation failed: %v", err)
	}
	again, err := LoadOrCreateAuthToken(path)
	if err != nil || token != again {
		t.Fatalf("token could not be reused: %v", err)
	}
	for _, content := range []string{"", "\n", "secret", token[2:], token + "00"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadOrCreateAuthToken(path); err == nil {
			t.Fatal("accepted invalid token file")
		}
	}
}

func TestAuthTokenFilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file permissions")
	}
	path := filepath.Join(t.TempDir(), AuthTokenFileName)
	if _, err := LoadOrCreateAuthToken(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected owner-only token file, got %v (%v)", info, err)
	}
	err = os.Chmod(path, 0o644) // #nosec G302 -- Exercise rejection of a public test file.
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateAuthToken(path); err == nil {
		t.Fatal("accepted a public token file")
	}
}

func TestConcurrentTokenCreation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, AuthTokenFileName)
	type result struct {
		token string
		err   error
	}
	const count = 8
	results := make(chan result, count)
	for i := 0; i < count; i++ {
		go func() {
			token, err := LoadOrCreateAuthToken(path)
			results <- result{token, err}
		}()
	}
	for i := 0; i < count; i++ {
		got := <-results
		token, err := ReadAuthToken(path)
		if got.err != nil || err != nil || token != got.token {
			t.Errorf("inconsistent token on startup: creation=%v read=%v", got.err, err)
		}
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatalf("expected a single token file, got %v (%v)", files, err)
	}
}
