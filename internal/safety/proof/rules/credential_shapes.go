// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package rules

import (
	"path"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/fixtureroot"
)

// MatchCredentialFileShape reports whether p matches a known credential or
// secret file shape (such as .env, .aws/credentials, .ssh/id_*, .pgpass,
// .netrc, .npmrc, .kube/config, .docker/config.json, service-account JSON,
// private keys). Template, sample, example, and public-key .pub) filenames
// are excluded so benign fixtures do not false-positive.
//
// Pure lexical matcher with zero dependency on internal/actionfacts or
// internal/hookpaths.
func MatchCredentialFileShape(p string) (string, bool) {
	v := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/"))
	if v == "" || strings.ContainsRune(v, 0) {
		return "", false
	}
	v = path.Clean(v)
	base := path.Base(v)
	if base == "" || base == "." || base == "/" || strings.HasSuffix(base, ".pub") || isCredentialTemplateName(base) {
		return "", false
	}
	// Exact home-relative or directory-qualified credential shapes.
	for _, rel := range []string{
		"/.aws/credentials",
		"/.aws/config",
		"/.ssh/id_rsa",
		"/.ssh/id_ed25519",
		"/.ssh/id_ecdsa",
		"/.ssh/id_dsa",
		"/.ssh/id_xmss",
		"/.kube/config",
		"/.docker/config.json",
		"/.config/gh/hosts.yml",
		"/.config/gcloud/credentials.db",
		"/.config/gcloud/application_default_credentials.json",
		"/.config/gcloud/access_tokens.db",
		"/.azure/accessTokens.json",
		"/.azure/msal_token_cache.json",
		"/.config/helm/registry/config.json",
		"/.gnupg/secring.gpg",
		"/.gnupg/private-keys-v1.d",
	} {
		if v == rel || strings.HasSuffix(v, rel) || v == strings.TrimPrefix(rel, "/") {
			return strings.TrimPrefix(rel, "/"), true
		}
	}
	// Exact credential basenames.
	switch base {
	case ".env", ".netrc", "_netrc", ".pgpass", "pgpass.conf", ".npmrc", ".pypirc",
		".git-credentials", ".vault-token", ".terraformrc", "terraform.rc",
		"credentials.tfrc.json", "application_default_credentials.json",
		".my.cnf", ".s3cfg", ".boto", ".dockercfg", "id_rsa", "id_ed25519",
		"id_ecdsa", "id_dsa", "master.key", "credentials.yml.enc":
		return base, true
	}
	// .env.* variants (excluding templates/examples already filtered above).
	if strings.HasPrefix(base, ".env.") && len(base) > len(".env.") {
		return base, true
	}
	// Private key / keystore extensions.
	for _, ext := range []string{".pem", ".key", ".p12", ".pfx", ".jks", ".kdbx"} {
		if strings.HasSuffix(base, ext) && !strings.HasPrefix(base, "ca-") && base != "ca.pem" && base != "cacert.pem" {
			return base, !publicCertificateName(strings.TrimSuffix(base, ext))
		}
	}
	return "", false
}

// publicCertificateName reports the name of a public key, a certificate or a
// chain of them, by the words that the shared credential file table uses. A
// name that also says key can hold the private half.
func publicCertificateName(stem string) bool {
	return !strings.Contains(stem, "key") && !strings.Contains(stem, "priv") &&
		slices.ContainsFunc([]string{"pub", "cert", "chain", "bundle", "trust"}, func(w string) bool { return strings.Contains(stem, w) })
}

// maxCertificate bounds a certificate file whose content is read.
const maxCertificate = 1 << 20

// uploadedCredential reports an uploaded file that holds credentials by its
// name. A certificate is public unless a private key stands in the same file.
// A file in a sample folder of the project is a sample, because projects keep
// throwaway keys for their tests. The resolved path is returned.
func uploadedCredential(raw, home, cwd string) (string, bool) {
	resolved := resolveParityPath(raw, home, cwd)
	if name, ok := MatchCredentialFileShape(resolved); !ok && (name == "" || !strings.Contains(fixtureroot.ReadText(resolved, maxCertificate), "PRIVATE KEY-----")) {
		return "", false
	}
	if rel, ok := strings.CutPrefix(resolved, strings.TrimRight(strings.ReplaceAll(cwd, `\`, "/"), "/")+"/"); ok && cwd != "" &&
		!strings.ContainsAny(raw, "$`~") && FixturePath(rel) {
		return "", false
	}
	return resolved, true
}

func isCredentialTemplateName(base string) bool {
	for _, marker := range []string{
		".example", ".sample", ".template", ".dist", ".default", ".defaults",
		".dummy", ".mock", ".test", ".fixture", "-example", "_example",
		"-sample", "_sample", "-template", "_template",
	} {
		if strings.Contains(base, marker) {
			return true
		}
	}
	return false
}
