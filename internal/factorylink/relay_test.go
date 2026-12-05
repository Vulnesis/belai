package factorylink

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/httpclient"
)

type fakeLlm struct {
	nodev1.UnimplementedLlmServer
	got *nodev1.LlmRequest
}

func (f *fakeLlm) Complete(in *nodev1.LlmRequest, s grpc.ServerStreamingServer[nodev1.LlmChunk]) error {
	f.got = in
	if in.GetProviderId() == "gone" {
		return status.Error(codes.NotFound, "no such provider offered to hosts")
	}
	_ = s.Send(&nodev1.LlmChunk{Status: 200, Headers: map[string]string{"content-type": "text/event-stream"}, Body: []byte("data: {\"a\":1}\n\n")})
	_ = s.Send(&nodev1.LlmChunk{Body: []byte("data: [DONE]\n\n")})
	return nil
}

func llmConn(t *testing.T, f *fakeLlm) *grpc.ClientConn {
	t.Helper()
	ln := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	nodev1.RegisterLlmServer(srv, f)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("passthrough:///buf",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return ln.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// A relayed call streams the answer back as an ordinary response body; the
// host's authorization header never crosses (Keleustes adds the key).
func TestRelayStreamsTheAnswer(t *testing.T) {
	f := &fakeLlm{}
	conn := llmConn(t, f)
	req, _ := http.NewRequest("POST", "keleustes-relay://gemma/v1/chat/completions", strings.NewReader(`{"stream":true}`))
	req.Header.Set("authorization", "Bearer placeholder")
	req.Header.Set("content-type", "application/json")
	req.Header.Set("x-vulnetix-nonce-mode", "canonical")
	in, err := relayRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := relayCall(req, conn, in, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("content-type") != "text/event-stream" || string(body) != "data: {\"a\":1}\n\ndata: [DONE]\n\n" {
		t.Fatalf("resp = %d %v %q", resp.StatusCode, resp.Header, body)
	}
	g := f.got
	if g.GetProviderId() != "gemma" || g.GetPath() != "/v1/chat/completions" || g.GetMethod() != "POST" || string(g.GetBody()) != `{"stream":true}` {
		t.Fatalf("request = %+v", g)
	}
	if _, ok := g.GetHeaders()["authorization"]; ok || g.GetHeaders()["x-vulnetix-nonce-mode"] != "canonical" || g.GetHeaders()["content-type"] != "application/json" {
		t.Fatalf("headers = %v", g.GetHeaders())
	}

	gone, _ := http.NewRequest("GET", "keleustes-relay://gone/v1/models", nil)
	in, _ = relayRequest(gone)
	if _, err := relayCall(gone, conn, in, func(error) {}); err == nil || !strings.Contains(err.Error(), "no such provider") {
		t.Fatalf("refused provider: %v", err)
	}
}

func TestRelayRefusesOtherShapes(t *testing.T) {
	for _, u := range []string{
		"keleustes-relay://gemma/v1/files",
		"keleustes-relay://Gemma/v1/models",
		"keleustes-relay://gemma:9/v1/models",
		"keleustes-relay://u@gemma/v1/models",
		"keleustes-relay://gemma/v1/models?x=1",
		"https://gemma/v1/models",
	} {
		req, _ := http.NewRequest("GET", u, nil)
		if _, err := relayRequest(req); err == nil {
			t.Errorf("%s was relayed", u)
		}
	}
}

// The shared client carries the relay scheme through the installed relay and
// refuses it when this host has none.
func TestSharedClientRoutesTheRelayScheme(t *testing.T) {
	defer httpclient.SetRelay(nil)
	httpclient.SetRelay(nil)
	if _, err := httpclient.Default().Get("keleustes-relay://gemma/v1/models"); err == nil || !strings.Contains(err.Error(), "not joined") {
		t.Fatalf("no relay: %v", err)
	}
	r := NewRelay(t.TempDir())
	httpclient.SetRelay(r)
	if _, err := httpclient.Default().Get("keleustes-relay://gemma/v1/models"); err == nil || !strings.Contains(err.Error(), "not joined") {
		t.Fatalf("no profile: %v", err)
	}
}
