// Package sessionorigin reduces validated structural facts for Workspace.
// It never reads prompts, approval state, provider files or clocks.
package sessionorigin

// Ref binds the checkout as well as the native session and profile. Native
// parent links may cross checkouts, but never profiles or backup namespaces.
type Identity struct {
	Provider, Profile, Archive, Ref, ID, Checkout string
}

type Kind uint8

const (
	Unavailable Kind = iota
	ProviderUser
	Launch
	Adoption // interactive send explicitly bound to a resumed session
	Child
	Background
	Conflict
)

type Fact struct {
	Kind   Kind
	Parent string
}

type Evidence struct {
	Identity
	user, launch, adopted, child, background, conflict bool
	parent                                             string
}

// NeedsExternalEvidence limits native history lookups to unresolved roots.
// Interactive parent context is often inherited by children. It cannot undo
// an explicit background purpose, child link, conflict or scoped interaction.
func (e Evidence) NeedsExternalEvidence() bool {
	return !(e.user || e.launch || e.adopted || e.child || e.background || e.conflict)
}

// Add is idempotent. Missing evidence never erases a stronger observation.
func (e *Evidence) Add(f Fact) {
	switch f.Kind {
	case ProviderUser:
		e.user = true
	case Launch:
		e.launch = true
	case Adoption:
		e.adopted = true
	case Background:
		e.background = true
	case Conflict:
		e.conflict = true
	case Child:
		e.child = true
		if f.Parent != "" {
			if f.Parent == e.ID || (e.parent != "" && e.parent != f.Parent) {
				e.conflict = true
			}
			e.parent = f.Parent
		}
	}
}

type Result struct {
	Origin, Reason, ParentRef string
}

type key struct{ provider, profile, archive, id string }

func (e Evidence) key(id string) key { return key{e.Provider, e.Profile, e.Archive, id} }

// Resolve returns results in input order. A duplicate native ID cannot
// resolve an edge, even when both checkouts have their own verified launches.
func Resolve(list []Evidence) []Result {
	index := make(map[key]int, len(list))
	refs := make(map[string]int, len(list))
	for i, e := range list {
		k := e.key(e.ID)
		if _, ok := index[k]; ok {
			index[k] = -1
		} else {
			index[k] = i
		}
		refs[e.Ref]++
	}
	results := make([]Result, len(list))
	next := make([]int, len(list))
	for i, e := range list {
		next[i] = -1
		if e.Ref == "" || e.ID == "" || e.Provider == "" || e.Profile == "" || refs[e.Ref] > 1 {
			e.conflict = true
		}
		var ref string
		if p, ok := index[e.key(e.parent)]; !e.conflict && ok && p >= 0 && e.parent != "" && refs[list[p].Ref] == 1 {
			ref = list[p].Ref
			next[i] = p
		}
		results[i] = e.result(ref)
	}
	// Each node has at most one parent. Walk every edge once, rejecting
	// exactly the cycle, even if entered through a non-cyclic descendant.
	seen := make([]int, len(list))
	for i := range list {
		n := i
		for n >= 0 && seen[n] == 0 {
			seen[n] = i + 1
			n = next[n]
		}
		if n >= 0 && seen[n] == i+1 {
			for j := n; ; j = next[j] {
				results[j] = Result{Origin: "unknown", Reason: "conflict"}
				if next[j] == n {
					break
				}
			}
		}
	}
	return results
}

func (e Evidence) result(parent string) Result {
	switch {
	case e.conflict:
		return Result{"unknown", "conflict", ""}
	case e.adopted:
		return Result{"user", "verified_adoption", parent}
	case (e.launch || e.user) && (e.child || e.background):
		return Result{"unknown", "conflict", ""}
	case e.launch:
		return Result{"user", "verified_launch", ""}
	case e.user:
		return Result{"user", "provider_user", ""}
	case e.child && parent != "":
		return Result{"subagent", "linked_child", parent}
	case e.child:
		return Result{"subagent", "unlinked_child", ""}
	case e.background:
		return Result{"background", "provider_background", ""}
	default:
		return Result{"unknown", "missing_evidence", ""}
	}
}
