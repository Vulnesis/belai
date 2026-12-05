package httpclient

import (
	"errors"
	"net/http"
	"sync"
)

// RelayScheme is the base URL scheme of a Keleustes-managed local model
// reached through Keleustes rather than directly
// (`keleustes-relay://<provider-id>/v1`, docs/keleustes.md#local-models). Only a
// provider profile of kind keleustes-broker may use it.
const RelayScheme = "keleustes-relay"

// ErrNoRelay is returned for a relay URL when this process has no Keleustes
// link to carry it.
var ErrNoRelay = errors.New("keleustes-relay: this host is not joined to Keleustes (belai connect)")

var (
	relayMu sync.RWMutex
	relay   http.RoundTripper
)

// SetRelay installs the transport that carries keleustes-relay:// requests
// (factorylink.Relay). nil removes it.
func SetRelay(rt http.RoundTripper) {
	relayMu.Lock()
	relay = rt
	relayMu.Unlock()
}

// relayRouter sends keleustes-relay:// requests to the installed relay and
// every other request to next. A WebFetch or tool fetch never reaches it:
// those build their own transport and check the URL first.
type relayRouter struct{ next http.RoundTripper }

func (r relayRouter) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL == nil || req.URL.Scheme != RelayScheme {
		return r.next.RoundTrip(req)
	}
	relayMu.RLock()
	rt := relay
	relayMu.RUnlock()
	if rt == nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, ErrNoRelay
	}
	return rt.RoundTrip(req)
}

// CloseIdleConnections forwards to next, so Client.CloseIdleConnections still
// drops the shared pool's idle connections.
func (r relayRouter) CloseIdleConnections() {
	if c, ok := r.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}
