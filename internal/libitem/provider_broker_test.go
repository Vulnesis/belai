package libitem

import (
	"strings"
	"testing"
)

// The document Keleustes installs for a local model it runs
// (kls-core llm::providers::dispatch_doc) validates, direct and relayed, and
// the relay scheme belongs to that kind alone.
func TestKeleustesBrokerProviderDocument(t *testing.T) {
	doc := func(kind, baseURL string) string {
		return `{"name":"local-gemma","providers":{"local-gemma":{"api":"openai-chat","api_key_env":"KLS_LOCAL_GEMMA_KEY","base_url":"` + baseURL +
			`","kind":"` + kind + `","models":[{"context_window":131072,"id":"gemma-4-e2b","name":"Gemma"}]}}}`
	}
	for _, u := range []string{"keleustes-relay://gemma/v1", "http://10.0.0.5:18090/v1"} {
		it, err := Validate(Provider, []byte(doc("keleustes-broker", u)))
		if err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		d, err := ParseProvider(it.Doc)
		if err != nil || d.Providers["local-gemma"].Kind != "keleustes-broker" || d.Providers["local-gemma"].BaseURL != u {
			t.Fatalf("%s: %+v %v", u, d, err)
		}
	}
	for _, bad := range []struct{ kind, url string }{
		{"openai-compatible", "keleustes-relay://gemma/v1"},
		{"", "keleustes-relay://gemma/v1"},
		{"keleustes-broker", "keleustes-relay://gemma/v2"},
		{"keleustes-broker", "keleustes-relay://Gemma/v1"},
		{"keleustes-broker", "keleustes-relay://u:p@gemma/v1"},
		{"keleustes-broker", "keleustes-relay://gemma:1/v1"},
		{"keleustes-broker", "ftp://gemma/v1"},
	} {
		if _, err := Validate(Provider, []byte(doc(bad.kind, bad.url))); err == nil {
			t.Errorf("%s %s validated", bad.kind, bad.url)
		} else if !strings.Contains(err.Error(), "base_url") && !strings.Contains(err.Error(), "kind") {
			t.Errorf("%s %s: %v", bad.kind, bad.url, err)
		}
	}
}
