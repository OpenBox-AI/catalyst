package main

import "path/filepath"

// resourcesDir is the resource lane's directory in an OpenBox home. Named on
// every platform, because uninstall sweeps it wherever it was left.
func resourcesDir(openboxHome string) string { return filepath.Join(openboxHome, "resources") }
