package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"os"
	"strings"

	"github.com/heroiclabs/nakama-common/runtime"
)

// The check of the server-to-server RPCs (specs/04-BACKEND.md section 4).
//
// A server-to-server RPC is called with the HTTP key and no user session.
// The call must also carry the value of MELLO_SERVER_RPC_SECRET in a request
// header. Only server-side callers hold the value. A client build does not,
// so a handler that a client calls must never use this check.
//
// An install with no secret refuses every one of these calls. A local stack
// opens them with MELLO_SERVER_RPC_OPEN=1. Never set that variable on an
// install that other people can reach: the HTTP key is in every client build.

const (
	// serverRPCSecretEnv names the environment variable with the server
	// secret.
	serverRPCSecretEnv = "MELLO_SERVER_RPC_SECRET"
	// serverRPCOpenEnv names the variable that opens the RPCs on an install
	// with no server secret. Only the value 1 does that. An install with a
	// secret does not read it.
	serverRPCOpenEnv = "MELLO_SERVER_RPC_OPEN"
	// serverRPCSecretHeader is the request header that carries the secret.
	serverRPCSecretHeader = "X-Mello-Server-Secret"
)

// requireServerCaller refuses a call that does not come from one of our own
// servers. It must be the first statement of the handler of a
// server-to-server RPC, and of no other handler: a handler that a client
// calls must never get it, because a client cannot send the server secret.
//
// It refuses a call with a user session, and a call that does not carry the
// value of serverRPCSecretEnv in serverRPCSecretHeader. With no secret it
// refuses every call, except on an install with serverRPCOpenEnv=1.
func requireServerCaller(ctx context.Context, rpc string) error {
	if uid, _ := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string); uid != "" {
		noteEvent("refused_server_call", rpc, uid)
		return runtime.NewError(rpc+" is server-to-server only", 7) // PERMISSION_DENIED
	}
	want := strings.TrimSpace(os.Getenv(serverRPCSecretEnv))
	if want == "" {
		if os.Getenv(serverRPCOpenEnv) == "1" {
			return nil
		}
		return runtime.NewError(rpc+" is closed: this install has no server secret", 7) // PERMISSION_DENIED
	}
	if !requestHasServerSecret(ctx, want) {
		noteEvent("refused_server_call", rpc, "")
		return runtime.NewError(rpc+" needs the server secret", 7) // PERMISSION_DENIED
	}
	return nil
}

// requestHasServerSecret reports whether a request header named
// serverRPCSecretHeader holds want. Nakama gives the handler the headers of an
// HTTP call with their canonical names and the metadata of a gRPC call with
// lower case names, so the name is matched without case.
func requestHasServerSecret(ctx context.Context, want string) bool {
	headers, _ := ctx.Value(runtime.RUNTIME_CTX_HEADERS).(map[string][]string)
	wantSum := sha256.Sum256([]byte(want))
	found := false
	for name, values := range headers {
		if !strings.EqualFold(name, serverRPCSecretHeader) {
			continue
		}
		for _, value := range values {
			// Compare digests in constant time: the time of the compare tells
			// nothing about the secret, not even its length.
			gotSum := sha256.Sum256([]byte(strings.TrimSpace(value)))
			if subtle.ConstantTimeCompare(gotSum[:], wantSum[:]) == 1 {
				found = true
			}
		}
	}
	return found
}

// serverCallerWarning is the line for the start log of an install with no
// server secret. Empty: there is a secret.
func serverCallerWarning() string {
	switch {
	case strings.TrimSpace(os.Getenv(serverRPCSecretEnv)) != "":
		return ""
	case os.Getenv(serverRPCOpenEnv) == "1":
		return serverRPCOpenEnv + "=1: the server-to-server RPCs need no secret. Only for a local stack"
	default:
		return serverRPCSecretEnv + " is not set: the server-to-server RPCs refuse every call"
	}
}
