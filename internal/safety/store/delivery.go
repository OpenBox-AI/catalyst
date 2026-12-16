package store

import (
	"crypto/sha256"
	"fmt"
)

// Delivery is where a cloud-mode hook drains its findings: the enrolled
// hook's origin and the run the findings belong to. It lives in the local
// journal only and never in openbox_safety.
type Delivery struct {
	Origin     string
	RunID      string
	Generation int
}

// OriginFor is the delivery scope of one enrolled hook: its provider, its
// core target and its developer identity. A changed enrollment on the same
// device drains under its own cursor.
func OriginFor(provider, base, did string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(provider+"\x00"+base+"\x00"+did)))
}

// Origins of the findings no hook produced: the resident scanner's and the
// transport proxy's. A cloud-mode hook drains them alongside its own, each
// once per enrolled hook, so their matches reach core.
const (
	OriginScanner = "scanner"
	OriginProxy   = "proxy"
)

// validOrigin is an enrolled hook's delivery scope or a hookless producer.
func validOrigin(o string) bool {
	return o == "" || o == OriginScanner || o == OriginProxy || hex64.MatchString(o)
}

// drainsTo reports whether a record of origin rec belongs to the drain of
// origin d: its own, or (for a hook's drain) a hookless producer's.
func drainsTo(rec, d string) bool {
	return rec == d || (d != "" && (rec == OriginScanner || rec == OriginProxy))
}
