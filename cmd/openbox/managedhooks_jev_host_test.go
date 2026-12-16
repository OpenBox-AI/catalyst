package main

import "testing"

func TestJevDownloadFollowsOnlyGitHubReleaseHosts(t *testing.T) {
	for host, want := range map[string]bool{
		"github.com": true, "release-assets.githubusercontent.com": true, "objects.githubusercontent.com": true,
		"huggingface.co": false, "cdn-lfs.hf.co": false, "evil.githubusercontent.com": false, "github.com.evil": false,
	} {
		if got := jevDownloadHost(host); got != want {
			t.Errorf("jevDownloadHost(%q) = %v, want %v", host, got, want)
		}
	}
}
