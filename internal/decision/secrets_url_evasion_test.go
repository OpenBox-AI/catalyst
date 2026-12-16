package decision

import (
	"strings"
	"testing"
)

// The passwords below are made up for the tests; none is a real credential.
// Names and failure messages never print one: a failure says which input.
const (
	remotePW = "Vq4!mR8xZ"
	shortPW  = "Zq3!x9L" // seven characters
)

func mustRedact(t *testing.T, name, in string, gone ...string) {
	t.Helper()
	out, cats, changed := NewRedactor().RedactText(in)
	if !changed || len(cats) == 0 {
		t.Errorf("%s: nothing was redacted", name)
		return
	}
	for _, g := range gone {
		if strings.Contains(out, g) {
			t.Errorf("%s: a password is still in the output", name)
		}
	}
}

// A URL's host ends at a character a host cannot hold, so the next URL in
// the text is its own match, and a password is cleared as harmless only when
// the whole authority is one loopback host.
func TestRedactURLPasswordsAfterAndBesideALoopbackURL(t *testing.T) {
	mustRedact(t, "a remote URL after a comma", "postgres://u:pw@localhost,https://user:"+remotePW+"@prod.example.com/x", remotePW)
	mustRedact(t, "a remote URL after a semicolon", "A=postgres://a:b@localhost;B=https://u:"+remotePW+"@prod.example.com", remotePW)
	mustRedact(t, "a remote URL after an ampersand", "u=postgres://a:b@localhost&v=https://u:"+remotePW+"@prod.example.com", remotePW)
	mustRedact(t, "a remote URL after a pipe", "postgres://a:b@localhost | psql https://u:"+remotePW+"@prod.example.com", remotePW)
	mustRedact(t, "a remote URL after an equals", "X=postgres://a:b@localhost=https://u:"+remotePW+"@prod.example.com", remotePW)
	mustRedact(t, "a second host in the authority", "mongodb://u:weak@localhost:27017,evil.com:27017/db", "weak")
	mustRedact(t, "a placeholder with a second host in the authority", "mongodb://u:password@localhost:27017,evil.com:27017/db", "password")
	mustRedact(t, "a placeholder with a trailing host list", "redis://default:password@127.0.0.1:6379,remote.example.com:6379", "password")
}

// How short or repetitive a password is says nothing about whether it is
// real, and a loopback address is often a tunnel to somewhere else.
func TestRedactShortURLPasswordsToLocalhost(t *testing.T) {
	mustRedact(t, "seven random characters", "psql postgres://admin:"+shortPW+"@localhost:5432/prod", shortPW)
	mustRedact(t, "a repeated letter", "redis-cli -u redis://default:aaaaaaaa@[::1]:6379", "aaaaaaaa")
	mustRedact(t, "two characters", "psql postgres://app:zq@127.0.0.1/app", ":zq@")
	mustRedact(t, "a short word that is not a placeholder", "psql postgres://app:hunter2@localhost/app", "hunter2")
}

// A name that ends in .localhost, or Docker's name for the host, is
// loopback only by the resolver's say-so.
func TestRedactURLPasswordsToNamesThatAreNotLoopback(t *testing.T) {
	mustRedact(t, "api.localhost", "DATABASE_URL=postgres://u:password@api.localhost/db", ":password@")
	mustRedact(t, "host.docker.internal", "DATABASE_URL=postgres://u:password@host.docker.internal:5432/db", ":password@")
	mustRedact(t, "a name under localhost.", "DATABASE_URL=postgres://u:password@evil.localhost./db", ":password@")
}

// A loopback authority proves nothing when the URL says elsewhere that the
// connection goes to another host, or when parsers disagree about where the
// authority ends; and a password that holds an @ is one password.
func TestRedactURLPasswordsWhereTheRealHostIsElsewhere(t *testing.T) {
	// libpq lets host, hostaddr or service in the query override the authority.
	mustRedact(t, "libpq host override", "postgresql://u:password@localhost/db?host=db.example.com", ":password@")
	mustRedact(t, "libpq hostaddr override", "postgresql://u:password@localhost/db?sslmode=require&hostaddr=203.0.113.9", ":password@")
	mustRedact(t, "libpq host list", "postgresql://u:password@localhost/db?host=localhost,db.example.com", ":password@")
	mustRedact(t, "libpq service override", "postgresql://u:password@localhost/db?service=prod", ":password@")
	mustRedact(t, "an encoded host override", "postgresql://u:password@localhost/db?host=db%2Eexample.com", ":password@")
	// The key may be percent-encoded; a client decodes it before it reads it.
	mustRedact(t, "an encoded host key", "postgresql://u:password@localhost/db?ho%73t=db.example.net", ":password@")
	mustRedact(t, "an upper-case encoded host key", "postgresql://u:password@localhost/db?HO%53T=db.example.net", ":password@")
	mustRedact(t, "a double-encoded host key", "postgresql://u:password@localhost/db?ho%2573t=db.example.net", ":password@")
	mustRedact(t, "an encoded hostaddr key", "postgresql://u:password@localhost/db?host%61ddr=203.0.113.9", ":password@")
	mustRedact(t, "a key that cannot be decoded", "postgresql://u:password@localhost/db?ho%zzst=db.example.net", ":password@")
	// A backslash ends the authority for one parser and is user info for another.
	mustRedact(t, "a backslash then another host", "http://u:admin@localhost\\@db.example.com", ":admin@")
	mustRedact(t, "a backslash then a path", "http://u:admin@localhost\\x", ":admin@")
	// The password runs to the last @, so no tail of it is left as a host.
	mustRedact(t, "an @ inside the password", "postgres://u:"+remotePW+"@tailPart@db.example.com", remotePW, "tailPart")
	mustRedact(t, "two @ inside the password", "postgres://u:a1B2@c3D4@e5F6@db.example.com", "a1B2", "c3D4", "e5F6")
	// Controls: loopback in the query, or a query that names no host, clears.
	for _, plain := range []string{
		"postgresql://u:password@localhost/db?host=localhost",
		"postgresql://u:password@localhost/db?sslmode=disable&connect_timeout=5",
		"postgresql://u:password@127.0.0.1:5432/db?hostaddr=127.0.0.1",
	} {
		if out, cats, changed := NewRedactor().RedactText(plain); changed {
			t.Errorf("%q redacted to %q (%v)", plain, out, cats)
		}
	}
}

// What still clears: a reference, or a known placeholder, to one loopback
// host, with or without a port.
func TestURLPasswordsThatProtectNothingStayReadable(t *testing.T) {
	for _, plain := range []string{
		"psql postgres://postgres:postgres@localhost:5432/app",
		"psql postgresql://app:password@127.0.0.1/app",
		"curl http://admin:pw@127.10.0.3:8080/health",
		"DATABASE_URL=postgres://u:password@0.0.0.0:5432/db",
		"redis-cli -u redis://default:password@[::1]:6379",
		"DATABASE_URL=postgres://u:${PGPASSWORD}@localhost/db",
		"DATABASE_URL=postgres://u:$PGPASSWORD@localhost/db",
		"set DATABASE_URL=postgres://u:%PGPASSWORD%@localhost/db",
	} {
		if out, cats, changed := NewRedactor().RedactText(plain); changed {
			t.Errorf("%q redacted to %q (%v)", plain, out, cats)
		}
	}
}
