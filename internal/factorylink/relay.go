package factorylink

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"google.golang.org/grpc"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/httpclient"
	"github.com/vulnesis/belai/internal/provider"
)

// relayMaxBody caps a request body sent over the relay (Keleustes refuses
// more than its gRPC decode limit).
const relayMaxBody = 32 << 20

// relayPaths are the only paths a relayed call may name; Keleustes checks
// the same list.
var relayPaths = map[string]bool{
	"/v1/chat/completions": true,
	"/v1/completions":      true,
	"/v1/embeddings":       true,
	"/v1/responses":        true,
	"/v1/models":           true,
	"/v1/nonces":           true,
}

// relayHeaders are the request headers passed through. Never authorization:
// the node certificate is this host's credential and Keleustes adds the
// provider key from its vault.
var relayHeaders = []string{"content-type", "accept", "traceparent", "x-belai-session-id", "x-vulnetix-nonce-mode"}

// Relay carries keleustes-relay://<provider-id>/v1/... requests to a
// Keleustes-managed local model with Llm.Complete on this host's node
// connection (docs/keleustes.md#local-models). It loads the active profile on
// first use, so a host that never calls a relayed provider never dials.
type Relay struct {
	home string

	mu sync.Mutex
	c  *Client
}

// NewRelay returns a relay for the node profile under belai home.
func NewRelay(home string) *Relay { return &Relay{home: home} }

// Install makes the shared HTTP clients carry keleustes-relay:// URLs
// through a relay for home.
func Install(home string) { httpclient.SetRelay(NewRelay(home)) }

func (r *Relay) client() (*Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.c != nil {
		return r.c, nil
	}
	p, err := Active(r.home)
	if errors.Is(err, ErrNoProfile) {
		return nil, httpclient.ErrNoRelay
	}
	if err != nil {
		return nil, err
	}
	c, err := NewClient(p)
	if err != nil {
		return nil, err
	}
	r.c = c
	return c, nil
}

// RoundTrip sends one request and streams the answer back as the body.
func (r *Relay) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer func() { _ = req.Body.Close() }()
	}
	in, err := relayRequest(req)
	if err != nil {
		return nil, err
	}
	c, err := r.client()
	if err != nil {
		return nil, err
	}
	conn, err := c.cc()
	if err != nil {
		return nil, err
	}
	return relayCall(req, conn, in, func(err error) { c.failed(conn, err) })
}

// relayRequest checks a relay URL and builds the Llm.Complete request.
func relayRequest(req *http.Request) (*nodev1.LlmRequest, error) {
	u := req.URL
	if u == nil || u.Scheme != httpclient.RelayScheme || u.User != nil || u.Port() != "" || u.RawQuery != "" {
		return nil, errors.New("keleustes-relay: malformed URL")
	}
	id := u.Hostname()
	if !provider.ValidRelayID(id) {
		return nil, errors.New("keleustes-relay: malformed provider id")
	}
	if !relayPaths[u.Path] {
		return nil, fmt.Errorf("keleustes-relay: path %q is not relayed", u.Path)
	}
	var body []byte
	if req.Body != nil {
		b, err := io.ReadAll(io.LimitReader(req.Body, relayMaxBody+1))
		if err != nil {
			return nil, err
		}
		if len(b) > relayMaxBody {
			return nil, errors.New("keleustes-relay: request body too large")
		}
		body = b
	}
	h := map[string]string{}
	for _, k := range relayHeaders {
		if v := req.Header.Get(k); v != "" {
			h[k] = v
		}
	}
	return &nodev1.LlmRequest{ProviderId: id, Method: req.Method, Path: u.Path, Headers: h, Body: body}, nil
}

// relayCall opens the stream and waits for the first chunk, which carries the
// status and headers. The rest of the stream becomes the response body.
func relayCall(req *http.Request, conn *grpc.ClientConn, in *nodev1.LlmRequest, failed func(error)) (*http.Response, error) {
	ctx, cancel := context.WithCancel(req.Context())
	stream, err := nodev1.NewLlmClient(conn).Complete(ctx, in)
	if err != nil {
		cancel()
		failed(err)
		return nil, fmt.Errorf("keleustes-relay: %w", err)
	}
	first, err := stream.Recv()
	if err != nil {
		cancel()
		if errors.Is(err, io.EOF) {
			return nil, errors.New("keleustes-relay: empty answer")
		}
		failed(err)
		return nil, fmt.Errorf("keleustes-relay: %w", err)
	}
	if first.GetError() != "" && first.GetStatus() == 0 {
		cancel()
		return nil, fmt.Errorf("keleustes-relay: %s", first.GetError())
	}
	status := int(first.GetStatus())
	if status < 100 || status > 599 {
		cancel()
		return nil, fmt.Errorf("keleustes-relay: bad status %d", status)
	}
	resp := &http.Response{
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		StatusCode: status,
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     http.Header{},
		Request:    req,
	}
	for k, v := range first.GetHeaders() {
		resp.Header.Set(k, v)
	}
	resp.ContentLength = -1
	resp.Body = &relayBody{stream: stream, cancel: cancel, buf: first.GetBody()}
	return resp, nil
}

// relayBody reads the remaining chunks of a Complete stream.
type relayBody struct {
	stream nodev1.Llm_CompleteClient
	cancel context.CancelFunc
	buf    []byte
	err    error
}

func (b *relayBody) Read(p []byte) (int, error) {
	for len(b.buf) == 0 {
		if b.err != nil {
			return 0, b.err
		}
		c, err := b.stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				b.err = io.EOF
			} else {
				b.err = fmt.Errorf("keleustes-relay: %w", err)
			}
			continue
		}
		if e := c.GetError(); e != "" {
			b.buf = c.GetBody()
			b.err = errors.New("keleustes-relay: " + strings.TrimSpace(e))
			continue
		}
		b.buf = c.GetBody()
	}
	n := copy(p, b.buf)
	b.buf = b.buf[n:]
	return n, nil
}

func (b *relayBody) Close() error {
	b.cancel()
	return nil
}
