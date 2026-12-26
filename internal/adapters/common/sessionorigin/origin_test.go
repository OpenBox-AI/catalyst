package sessionorigin

import "testing"

func TestResolve(t *testing.T) {
	id := Identity{Provider: "test", Profile: "profile", Ref: "chat", ID: "a"}
	for _, tc := range []struct {
		name         string
		facts        []Fact
		want, parent string
	}{
		{"unavailable", nil, "unknown", ""},
		{"confirmed", []Fact{{Kind: ProviderUser}}, "user", ""},
		{"confirmed launch", []Fact{{Kind: Launch}}, "user", ""},
		{"observer", []Fact{{Kind: Background}}, "background", ""},
		{"orphan", []Fact{{Kind: Child, Parent: "missing"}}, "subagent", ""},
		{"async child", []Fact{{Kind: Child, Parent: "b"}, {Kind: Background}}, "subagent", "parent"},
		{"incompatible", []Fact{{Kind: Child, Parent: "b"}, {Kind: Launch}}, "unknown", ""},
		{"user and internal", []Fact{{Kind: ProviderUser}, {Kind: Background}}, "unknown", ""},
		{"adopted", []Fact{{Kind: Child, Parent: "b"}, {Kind: Adoption}}, "user", "parent"},
		{"self", []Fact{{Kind: Child, Parent: "a"}}, "unknown", ""},
		{"conflicting", []Fact{{Kind: Child, Parent: "b"}, {Kind: Child, Parent: "other"}}, "unknown", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries := []Evidence{{Identity: id}, {Identity: Identity{Provider: "test", Profile: "profile", Ref: "parent", ID: "b"}}}
			for _, f := range tc.facts {
				entries[0].Add(f)
			}
			got := Resolve(entries)[0]
			if got.Origin != tc.want || got.ParentRef != tc.parent || got.Reason == "" {
				t.Fatalf("%+v", got)
			}
			entries[0] = Evidence{Identity: id}
			for i := len(tc.facts) - 1; i >= 0; i-- {
				entries[0].Add(tc.facts[i])
				entries[0].Add(tc.facts[i])
			}
			if replay := Resolve(entries)[0]; replay != got {
				t.Fatalf("reordered duplicate events: %+v", replay)
			}
		})
	}
}

func TestNamespaceAndCycles(t *testing.T) {
	entries := []Evidence{
		{Identity: Identity{Provider: "test", Profile: "p", Ref: "A", ID: "a"}},
		{Identity: Identity{Provider: "test", Profile: "p", Ref: "B", ID: "b"}},
	}
	entries[0].Add(Fact{Kind: Child, Parent: "b"})
	entries[1].Add(Fact{Kind: Child, Parent: "a"})
	for _, r := range Resolve(entries) {
		if r.Origin != "unknown" || r.ParentRef != "" {
			t.Fatal(r)
		}
	}
	for _, other := range []Identity{
		{Provider: "other", Profile: "p", Ref: "B", ID: "b"},
		{Provider: "test", Profile: "other", Ref: "B", ID: "b"},
		{Provider: "test", Profile: "p", Archive: "other", Ref: "B", ID: "b"},
	} {
		entries[1] = Evidence{Identity: other}
		if r := Resolve(entries)[0]; r.Origin != "subagent" || r.ParentRef != "" {
			t.Fatal(r)
		}
	}
}

func TestConflictingParentsNeverCreateOrderDependentCycle(t *testing.T) {
	for _, parents := range [][]string{{"b", "missing"}, {"missing", "b"}} {
		list := []Evidence{
			{Identity: Identity{Provider: "test", Profile: "p", Ref: "A", ID: "a"}},
			{Identity: Identity{Provider: "test", Profile: "p", Ref: "B", ID: "b"}},
		}
		for _, parent := range parents {
			list[0].Add(Fact{Kind: Child, Parent: parent})
		}
		list[1].Add(Fact{Kind: Child, Parent: "a"})
		got := Resolve(list)
		if got[0].Reason != "conflict" || got[1].Origin != "subagent" {
			t.Fatalf("%v: %+v", parents, got)
		}
	}
}
