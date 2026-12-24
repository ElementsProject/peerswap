// Package peerswaprpc provides the PeerSwap RPC service and client bindings.
package peerswaprpc

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const (
	// AuthTokenFileName is the name of the token file in the data directory.
	AuthTokenFileName = "auth.token"

	authTokenBytes = 32
	// The REST gateway passes the HTTP header of the same name on to gRPC.
	authHeader = "authorization"
	authScheme = "bearer"
)

var errUnauthenticated = status.Error(codes.Unauthenticated, "missing or invalid RPC bearer token")

// LoadOrCreateAuthToken returns the token that clients have to present. It
// creates the file with a random token if there is none.
func LoadOrCreateAuthToken(path string) (string, error) {
	token, err := ReadAuthToken(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return token, err
	}

	raw := make([]byte, authTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token = hex.EncodeToString(raw)

	// Publish a complete, mode 0600 file without replacing the token of
	// another process that may be starting at the same time.
	tmp, err := os.CreateTemp(filepath.Dir(path), AuthTokenFileName+".*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // Best-effort cleanup.
	if _, err := tmp.WriteString(token + "\n"); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return ReadAuthToken(path)
		}
		return "", err
	}
	return token, nil
}

// ReadAuthToken loads an owner-only file containing a hex-encoded RPC token.
func ReadAuthToken(path string) (string, error) {
	f, err := os.Open(path) // #nosec G304 -- The local operator chooses the token file.
	if err != nil {
		return "", err
	}
	defer f.Close() //nolint:errcheck // The token file is read-only.
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("expected a regular RPC token file at %s", path)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("RPC token file %s must be accessible only by its owner (chmod 600)", path)
	}
	// Allow a trailing LF or CRLF.
	content, err := io.ReadAll(io.LimitReader(f, 2*authTokenBytes+3))
	if err != nil {
		return "", err
	}
	token, _ := strings.CutSuffix(string(content), "\n")
	token, _ = strings.CutSuffix(token, "\r")
	if raw, err := hex.DecodeString(token); err != nil || len(raw) != authTokenBytes {
		return "", fmt.Errorf("expected %d hex-encoded bytes in %s", authTokenBytes, path)
	}
	return token, nil
}

// AuthServerOptions makes a gRPC server reject every call without the token.
func AuthServerOptions(token string) []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.UnaryInterceptor(
			func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
				if !isAuthorized(ctx, token) {
					return nil, errUnauthenticated
				}
				return handler(ctx, req)
			},
		),
		grpc.StreamInterceptor(
			func(srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
				if !isAuthorized(stream.Context(), token) {
					return errUnauthenticated
				}
				return handler(srv, stream)
			},
		),
	}
}

func isAuthorized(ctx context.Context, token string) bool {
	if token == "" {
		return false
	}
	values := metadata.ValueFromIncomingContext(ctx, authHeader)
	if len(values) != 1 {
		return false
	}
	scheme, got, ok := strings.Cut(values[0], " ")
	return ok && strings.EqualFold(scheme, authScheme) &&
		subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(token)) == 1
}

type tokenCredentials string

// NewAuthCredentials returns credentials for clients of AuthServerOptions.
func NewAuthCredentials(token string) credentials.PerRPCCredentials {
	return tokenCredentials(token)
}

func (t tokenCredentials) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{authHeader: "Bearer " + string(t)}, nil
}

// RequireTransportSecurity returns false as peerswapd does not support TLS.
func (tokenCredentials) RequireTransportSecurity() bool { return false }
