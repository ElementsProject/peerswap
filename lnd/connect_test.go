package lnd

import (
	"context"
	"testing"

	grpc_retry "github.com/grpc-ecosystem/go-grpc-middleware/retry"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestUnaryRetriesLndStartup(t *testing.T) {
	retry := grpc_retry.UnaryClientInterceptor(
		grpc_retry.WithCodes(defaultGrpcRetryCodes...),
		grpc_retry.WithCodesAndMatchingMessage(defaultGrpcRetryCodesWithMsg...),
		grpc_retry.WithMax(defaultMaxGrpcRetries),
		grpc_retry.WithBackoff(grpc_retry.BackoffLinear(0)),
	)

	const locked = "wallet locked, unlock it to enable full RPC access"
	for _, tc := range []struct {
		name      string
		err       error
		failures  int
		wantCalls int
		wantCode  codes.Code
	}{
		{"starting", status.Error(codes.Unknown, "waiting to start, RPC services not available"), 1, 2, codes.OK},
		{"unlocking", status.Error(codes.Unknown, locked), 1, 2, codes.OK},
		{"still locked", status.Error(codes.Unknown, locked), defaultMaxGrpcRetries, defaultMaxGrpcRetries, codes.Unknown},
		{"other error", status.Error(codes.Unknown, "wallet not created"), 1, 1, codes.Unknown},
		{"other code", status.Error(codes.PermissionDenied, locked), 1, 1, codes.PermissionDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			invoke := func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
				calls++
				if calls <= tc.failures {
					return tc.err
				}
				return nil
			}
			err := retry(context.Background(), "/lnrpc.Lightning/GetInfo", nil, nil, nil, invoke)
			if calls != tc.wantCalls || status.Code(err) != tc.wantCode {
				t.Fatalf("got %d calls and %v, want %d calls and %v", calls, err, tc.wantCalls, tc.wantCode)
			}
		})
	}
}
