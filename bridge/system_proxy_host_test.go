package bridge

import (
	"strings"
	"testing"
)

func TestValidateHostSystemProxyRequest(t *testing.T) {
	tests := []struct {
		name    string
		request hostRequest
	}{
		{
			name:    "unsupported proxy type",
			request: hostRequest{ProxyType: "pac"},
		},
		{
			name:    "oversized proxy server",
			request: hostRequest{ProxyServer: strings.Repeat("x", 2049)},
		},
		{
			name:    "oversized service list",
			request: hostRequest{ProxyServices: make([]string, 65)},
		},
		{
			name:    "service containing a null byte",
			request: hostRequest{ProxyServices: []string{"Wi-Fi\x00"}},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := validateHostSystemProxyRequest(test.request); err == nil {
				t.Fatal("expected invalid system proxy request to be rejected")
			}
		})
	}

	if err := validateHostSystemProxyRequest(hostRequest{ProxyType: "mixed", ProxyServices: []string{"Wi-Fi"}}); err != nil {
		t.Fatalf("valid system proxy request rejected: %v", err)
	}
}

func TestValidateHostSystemDNSRequest(t *testing.T) {
	if err := validateHostSystemDNSRequest(hostRequest{DNSServers: strings.Repeat("1", 2049)}); err == nil {
		t.Fatal("expected oversized DNS request to be rejected")
	}
	if err := validateHostSystemDNSRequest(hostRequest{DNSServers: "1.1.1.1", ProxyServices: []string{"Wi-Fi"}}); err != nil {
		t.Fatalf("valid system DNS request rejected: %v", err)
	}
}
