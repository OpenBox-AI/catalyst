package builtin

import "bytes"

// CatalogueJSON returns a copy of the embedded catalogue file's exact bytes,
// which is what its release signature covers.
func CatalogueJSON() []byte { return bytes.Clone(catalogueJSON) }
