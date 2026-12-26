package server

import "testing"

func TestConfiguredNetworkLinks(t *testing.T) {
	links := configuredNetworkLinks(map[string]string{
		"Testnet3":       "/testnet3/",
		"Notarynet":      "http://127.0.0.1:19156/notarynet/",
		"Public host":    "https://example.org/",
		"User info":      "http://user:pass@localhost:19156/",
		"JavaScript":     "javascript:alert(1)",
		"Proto relative": "//example.org/",
		"Backslash":      `\\example.org\\`,
	})
	if len(links) != 2 {
		t.Fatalf("accepted %d configured network links, want two local links: %+v", len(links), links)
	}
	if links[0].Label != "Notarynet" || string(links[0].URL) != "http://127.0.0.1:19156/notarynet/" || links[1].Label != "Testnet3" {
		t.Fatalf("network links are not sorted or were changed: %+v", links)
	}
}
