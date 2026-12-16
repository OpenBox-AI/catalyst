package devicelogin

import "testing"

// TestSameDeployment two hosts belong to one deployment when they share a
// registrable domain under the public suffix list -- private suffixes
// included, so two tenants of one hosting platform are not one deployment --
// after case and a trailing dot are normalized. An IP literal matches only
// itself; localhost matches localhost for local development.
func TestSameDeployment(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"api.node.lat", "identity.node.lat", true},
		{"API.Node.Lat", "identity.node.lat", true},
		{"node.lat", "evil-node.lat", false},
		{"api.node.lat", "evil-node.lat", false},
		{"api.acme.co.uk", "identity.acme.co.uk", true},
		{"x.co.uk", "evil.co.uk", false},
		{"acme.herokuapp.com", "evil.herokuapp.com", false},
		{"api.acme.herokuapp.com", "id.acme.herokuapp.com", true},
		{"api.node.lat.", "identity.node.lat", true},
		{"api.node.lat.", "evil.lat.", false},
		{"10.0.0.5", "192.168.0.5", false},
		{"10.0.0.5", "10.0.0.5", true},
		{"10.0.0.5", "api.node.lat", false},
		{"::1", "::1", true},
		{"127.0.0.1", "127.0.0.1", true},
		{"localhost", "localhost", true},
		// A local stack: the backend on 127.0.0.1, its identity provider on
		// localhost. Loopback names one machine, so it is one deployment.
		{"localhost", "127.0.0.1", true},
		{"localhost", "::1", true},
		{"127.0.0.1", "::1", true},
		{"localhost", "10.0.0.5", false},
		{"127.0.0.1", "api.node.lat", false},
		{"", "api.node.lat", false},
		{"co.uk", "co.uk", false},
	} {
		if got := SameDeployment(tc.a, tc.b); got != tc.want {
			t.Errorf("SameDeployment(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
		if got := SameDeployment(tc.b, tc.a); got != tc.want {
			t.Errorf("SameDeployment(%q, %q) = %v, want %v (not symmetric)", tc.b, tc.a, got, tc.want)
		}
	}
}
