package constraints

import "testing"

func TestGlob_DoubleStar(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          bool
	}{
		{"/w/example-backend/**", "/w/example-backend/src/dto/login.ts", true},
		{"/w/example-backend/**", "/w/example-backend", true},
		{"/w/example-backend/**", "/w/example-backend-old/x.ts", false},
		{"/w/example-backend/**", "/w/example-fe/src/a.ts", false},
		{"/w/example-fe/src/**/*.{ts,tsx,css}", "/w/example-fe/src/globals.css", true},
		{"/w/example-fe/src/**/*.{ts,tsx,css}", "/w/example-fe/src/components/pages/login/organization-login-form.tsx", true},
		{"/w/example-fe/src/**/*.{ts,tsx,css}", "/w/example-fe/src/components/x.md", false},
		{"/w/example-fe/src/**/*.{ts,tsx,css}", "/w/example-fe/package.json", false},
		{"/w/**/dto/*.ts", "/w/a/b/c/dto/login.ts", true},
		{"/w/**/dto/*.ts", "/w/dto/login.ts", true},
		{"/w/**/dto/*.ts", "/w/a/dto/sub/login.ts", false},
		{"/w/*.ts", "/w/a/b.ts", false},
		{"/w/[ab].ts", "/w/a.ts", true},
		{"/w/x/**", "/w/x/", true},
		{"/w/x/[", "/w/x/[", false}, // a malformed pattern matches nothing
	}
	for _, c := range cases {
		if got := Match(c.pattern, c.path); got != c.want {
			t.Errorf("Match(%q, %q) = %v, want %v", c.pattern, c.path, got, c.want)
		}
	}
}
