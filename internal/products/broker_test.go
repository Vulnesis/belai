package products

import (
	"context"
	"testing"
)

func TestBrokerStates(t *testing.T) {
	for _, c := range []struct{ doc, state string }{
		{`{"version":"0.1.0-rc.8","joined":false,"service":"absent"}`, "installed"},
		{`{"version":"0.1.0-rc.8","joined":true,"node_id":"n","service":"inactive"}`, "configured"},
		{`{"version":"0.1.0-rc.8","joined":true,"node_id":"n","service":"active"}`, "active"},
	} {
		bin := t.TempDir()
		stub(t, bin, BrokerBinary, `"status --json") echo '`+c.doc+`';;`)
		st := testProber(t, bin).Probe(context.Background(), Broker, true)
		if st.State != c.state || st.Version != "0.1.0-rc.8" || st.InstallMethod != "direct" {
			t.Errorf("%s: %+v", c.doc, st)
		}
	}
	p := testProber(t, t.TempDir())
	if st := p.Probe(context.Background(), Broker, true); st.State != "absent" {
		t.Fatalf("absent = %+v", st)
	}
	p.GOOS = "windows"
	if st := p.Probe(context.Background(), Broker, true); st.State != "unsupported" {
		t.Fatalf("windows = %+v", st)
	}
	bin := t.TempDir()
	stub(t, bin, BrokerBinary, `"status --json") echo 'not json';;`)
	if st := testProber(t, bin).Probe(context.Background(), Broker, true); st.State != "installed" || len(st.Degraded) != 1 {
		t.Fatalf("old broker = %+v", st)
	}
}
