//go:build !windows

package hookflow

func explicitFileIdentity(root, rel string) (id string, dir, ok bool) {
	return fileIdentity(root, rel)
}

func explicitTarget(root, name string, remove bool) (scopeTarget, bool) {
	return placeTarget(root, name, remove)
}

func explicitFileFact(root string, t scopeTarget) catalystFact {
	return scopeFileFact(root, t)
}

func explicitScopeFacts(in PerCallInput, f perCallFrame, inspection string) (scopeFacts, bool) {
	return readScopeFacts(in, f, inspection)
}
