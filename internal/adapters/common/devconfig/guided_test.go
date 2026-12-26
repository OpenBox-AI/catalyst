package devconfig

import "testing"

// Only a development build may let the routing table decide who settles a held
// action.
func TestGuidedRoutingSwitch(t *testing.T) {
	previous := BuildChannel
	t.Cleanup(func() { BuildChannel = previous })
	for _, tc := range []struct {
		channel, value string
		want           bool
	}{
		{"", "on", true}, {"", "", false}, {"", "off", false}, {"", "1", false}, {"", "ON", false}, {"", "revision", false},
		{ReleaseChannel, "", false}, {ReleaseChannel, "on", false},
	} {
		BuildChannel = tc.channel
		t.Setenv(EnvGuidedRouting, tc.value)
		if got := GuidedRouting(); got != tc.want {
			t.Errorf("%+v: %t", tc, got)
		}
	}
}

// The check over several steps always records. It speaks only in a development
// build with routing, and nothing turns the record off.
func TestGuidedSequencesSwitch(t *testing.T) {
	previous := BuildChannel
	t.Cleanup(func() { BuildChannel = previous })
	for _, tc := range []struct{ channel, routing, value, want string }{
		{"", "on", "on", SequencesOn}, {"", "on", "", SequencesSilent}, {"", "", "", SequencesSilent},
		{"", "", "on", SequencesSilent}, {"", "on", "off", SequencesSilent}, {"", "on", "ON", SequencesSilent},
		{ReleaseChannel, "", "", SequencesSilent}, {ReleaseChannel, "on", "on", SequencesSilent}, {ReleaseChannel, "", "off", SequencesSilent},
	} {
		BuildChannel = tc.channel
		t.Setenv(EnvGuidedRouting, tc.routing)
		t.Setenv(EnvGuidedSequences, tc.value)
		if got := GuidedSequences(); got != tc.want {
			t.Errorf("%+v: %q", tc, got)
		}
	}
}
