package analysis

import "testing"

// TestExtractPrefixFieldsHostWithoutPort pins that a query's host leaves
// the client port out, as the global host tables do: csvlog writes
// connection_from as "host:port", a stderr %r prefix as "host(port)".
func TestExtractPrefixFieldsHostWithoutPort(t *testing.T) {
	for _, client := range []string{"10.89.50.30", "10.89.50.30:33218", "10.89.50.30(33218)"} {
		_, _, host, _ := extractPrefixFields("[529]: user=shop_web,db=shop,app=shop-web,client=" + client + " LOG:  duration: 4.490 ms  execute <unnamed>: SELECT 1")
		if host != "10.89.50.30" {
			t.Errorf("client=%s: host %q, want 10.89.50.30", client, host)
		}
	}
	// Hosts without a port stay as they are.
	for _, client := range []string{"2001:db8::1", "app-server.example.com"} {
		_, _, host, _ := extractPrefixFields("[529]: user=shop_web,db=shop,client=" + client + " LOG:  duration: 1.000 ms  statement: SELECT 1")
		if host != client {
			t.Errorf("client=%s: host %q", client, host)
		}
	}
}
