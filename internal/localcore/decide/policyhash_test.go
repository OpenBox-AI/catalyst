package decide

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

type hashVectors struct {
	Version   string `json:"version"`
	Canonical []struct {
		Name      string          `json:"name"`
		Value     json.RawMessage `json:"value"`
		Canonical string          `json:"canonical"`
		SHA256    string          `json:"sha256"`
	} `json:"canonical"`
	Policy []struct {
		Name       string            `json:"name"`
		Members    []json.RawMessage `json:"members"`
		Settings   Settings          `json:"settings"`
		Canonical  string            `json:"canonical"`
		PolicyHash string            `json:"policy_hash"`
	} `json:"policy"`
}

func loadVectors(t *testing.T) hashVectors {
	t.Helper()
	raw, err := os.ReadFile("testdata/hash-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v hashVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if v.Version != ProjectionVersion {
		t.Fatalf("vectors are for %q, the code projects %q", v.Version, ProjectionVersion)
	}
	if len(v.Canonical) < 10 || len(v.Policy) < 8 {
		t.Fatalf("vector file holds %d canonical and %d policy cases; it was truncated", len(v.Canonical), len(v.Policy))
	}
	return v
}

func decodeValue(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	n, err := Normalize(v)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// The encoder reproduces the independent oracle's bytes for every encoding
// case: key order by code point, the minimal escape set, raw U+2028 and
// non-BMP text, no HTML escaping.
func TestCanonical_SharedVectors(t *testing.T) {
	for _, c := range loadVectors(t).Canonical {
		t.Run(c.Name, func(t *testing.T) {
			got, err := Canonical(decodeValue(t, c.Value))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != c.Canonical {
				t.Fatalf("canonical =\n  %s\nwant\n  %s", got, c.Canonical)
			}
			sum := sha256.Sum256(got)
			if hex.EncodeToString(sum[:]) != c.SHA256 {
				t.Fatalf("sha256 mismatch for %s", c.Name)
			}
		})
	}
}

// The policy hash over each vector's members equals the oracle's, so a
// reordered snapshot hashes alike and a semantic or status change does not.
func TestPolicyHash_SharedVectors(t *testing.T) {
	for _, c := range loadVectors(t).Policy {
		t.Run(c.Name, func(t *testing.T) {
			members := make([]Member, 0, len(c.Members))
			for _, raw := range c.Members {
				var m Member
				dec := json.NewDecoder(bytes.NewReader(raw))
				dec.UseNumber()
				dec.DisallowUnknownFields()
				if err := dec.Decode(&m); err != nil {
					t.Fatal(err)
				}
				members = append(members, m)
			}
			p, err := Projection(members, c.Settings)
			if err != nil {
				t.Fatal(err)
			}
			got, err := Canonical(p)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != c.Canonical {
				t.Fatalf("projection =\n  %s\nwant\n  %s", got, c.Canonical)
			}
			h, err := PolicyHash(members, c.Settings)
			if err != nil || h != c.PolicyHash {
				t.Fatalf("policy hash = %s, %v; want %s", h, err, c.PolicyHash)
			}
		})
	}
}

// A value the other language would encode differently never hashes.
func TestCanonical_RefusesValuesWithoutAPortableForm(t *testing.T) {
	for name, v := range map[string]any{
		"float":        1.5,
		"invalid utf8": string([]byte{0xff, 0xfe}),
		"struct":       struct{}{},
	} {
		if _, err := Canonical(v); err == nil {
			t.Errorf("%s: Canonical accepted %v", name, v)
		}
	}
	if _, err := Normalize(1.5); err == nil {
		t.Error("Normalize accepted a fractional number")
	}
	if _, err := Projection([]Member{{RuleUID: "a"}, {RuleUID: "a"}}, Settings{}); err == nil {
		t.Error("a rule listed twice in one snapshot hashed")
	}
}
