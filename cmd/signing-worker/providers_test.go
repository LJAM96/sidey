package main

import (
	"reflect"
	"testing"
)

func TestConfiguredProvidersPreserveOrder(t *testing.T) {
	urls, err := configuredProviders("http://127.0.0.1:6970/", "https://example.test/, https://example.test,")
	want := []string{"http://127.0.0.1:6970", "https://example.test"}
	if err != nil || !reflect.DeepEqual(urls, want) {
		t.Fatalf("got %v, %v", urls, err)
	}
}

func TestConfiguredProvidersRejectInsecureRemote(t *testing.T) {
	for _, url := range []string{"http://example.test", "https://user:pass@example.test", "https://example.test/?secret=1"} {
		if _, err := configuredProviders("http://localhost:6970", url); err == nil {
			t.Fatalf("accepted invalid fallback %q", url)
		}
	}
}
