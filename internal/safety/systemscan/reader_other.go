//go:build !unix

package systemscan

import "os"

func identity(*os.File) (fileIdentity, error) { return fileIdentity{}, errUnsupported }

// Fail closed on platforms without the descriptor-relative reader.
func openCandidate(string, bool, bool) (*os.File, error) { return nil, errUnsupported }
