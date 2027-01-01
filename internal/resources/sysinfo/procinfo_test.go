//go:build darwin || linux

package sysinfo

import (
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
)

// A vault password under a name that does not look secret (DB_PASS, MYSQL_PWD) is still never
// kept for a restart: `openbox vault run` names what it set, in any order.
func TestVaultVarsNeverKept(t *testing.T) {
	var p ProcInfo
	for _, kv := range [][2]string{{"MYSQL_PWD", "hunter2"}, {"PATH", "/bin"}, {VaultVarsEnv, "DB_USER,MYSQL_PWD"}, {"DB_USER", "ash"}} {
		p.addEnv(kv[0], kv[1])
	}
	p.finish()
	if _, ok := p.Env["MYSQL_PWD"]; ok {
		t.Fatal("a vault password was kept")
	}
	if _, ok := p.Env["DB_USER"]; ok {
		t.Fatal("a vault variable was kept")
	}
	if p.Env["PATH"] != "/bin" {
		t.Fatalf("env %v", p.Env)
	}
}

// A restart keeps a short list of variables. A credential under any other name, or an address
// with a password under a name on the list, is left out, and only its name is told.
func TestRestartKeepsNoCredential(t *testing.T) {
	keep := []string{"HOME=/Users/x", "LC_ALL=C", "NODE_ENV=dev", "NVM_DIR=/Users/x/.nvm", "PATH=/bin", "PORT=3000", "npm_package_version=1.2.3"}
	drop := []string{"DATABASE_URL=postgres://app:v-1@db/x", "DB_PASS=v-2", "ENCRYPTION_KEY=v-3", "GH_PAT=v-4", "HOST=redis://:v-5@cache",
		"MYSQL_PWD=v-6", "STRIPE_KEY=v-7", "BUCKET=v-8", "HTTPS_PROXY=http://u:v-9@p", "UPLOAD_DIR=v-10", "WEBHOOK_SECRET_PATH=/v-12", "npm_package_config_api_token=v-13", "CF_API_TOKEN=v-11"}
	p := ProcInfo{Argv: []string{"node", "server.js", "--port=3000"}}
	for _, kv := range slices.Concat(drop, keep, []string{"SHLVL=1", "__CF_USER_TEXT_ENCODING=x", "npm_lifecycle_event=dev", "TERM_PROGRAM=x", "CLAUDECODE=1"}) {
		k, v, _ := strings.Cut(kv, "=")
		p.addEnv(k, v)
	}
	p.finish()
	argv, env, without := p.Restart()
	if len(argv) != 3 || !slices.Equal(env, keep) {
		t.Fatalf("argv %q, env %q", argv, env)
	}
	// What it most likely needs is told first.
	want := []string{"CF_API_TOKEN", "DATABASE_URL", "DB_PASS", "ENCRYPTION_KEY", "GH_PAT", "MYSQL_PWD", "STRIPE_KEY", "npm_package_config_api_token", "BUCKET", "HOST", "HTTPS_PROXY", "UPLOAD_DIR", "WEBHOOK_SECRET_PATH"}
	if !slices.Equal(without, want) {
		t.Fatalf("left out %q, want %q", without, want)
	}
	for _, argv := range [][]string{{"node", "--db-password", "v-9"}, {"node", "--password", "-v-9"}, {"sh", "-c", "DB_PASS=v-9 node s.js"}, {"node", "--url=redis://:v-9@h"}} {
		p.Argv = argv
		if argv, env, _ := p.Restart(); argv != nil || env != nil {
			t.Fatalf("kept a command that holds a password: %q", argv)
		}
	}
	for _, argv := range [][]string{{"node", "--token", "--port", "3"}, {"npm", "run", "auth:dev"}, {"x", "--max-token", "4096"}, {"node", "a key b"}, {"next", "dev", "--region", "asia-southeast1"}, {"x", "--token"}} {
		p.Argv = argv
		if argv, _, _ := p.Restart(); argv == nil {
			t.Fatalf("dropped a command with no credential: %q", p.Argv)
		}
	}
}

func TestHideCredentials(t *testing.T) {
	for in, want := range map[string]string{
		"psql postgres://app:v-1@db/x":                                             "psql postgres://[hidden]@db/x",
		"git clone https://abcdefghijklmnopqrstuvwx@h/r":                           "git clone https://[hidden]@h/r",
		"x --password v-1 --port 3":                                                "x --password [hidden] --port 3",
		"x --db.password=v-1":                                                      "x --db.password=[hidden]",
		"x --verbose --token v-1":                                                  "x --verbose --token [hidden]",
		`sh -c "DB_PASS='a b' node s.js"`:                                          `sh -c "DB_PASS=[hidden] node s.js"`,
		"env STRIPE_KEY=v-1 node s.js":                                             "env STRIPE_KEY=[hidden] node s.js",
		"java -Dspring.datasource.password=v-1 -jar a":                             "java -Dspring.datasource.password=[hidden] -jar a",
		"curl -H Authorization: Bearer abcdefgh12345":                              "curl -H Authorization: [hidden]",
		"curl http://h/p?a=1&api_key=v-1":                                          "curl http://h/p?a=1&api_key=[hidden]",
		"curl http://h/p?api_key=v-1":                                              "curl http://h/p?api_key=[hidden]",
		"java -Durl=jdbc:postgresql://h/db?password=v-1 -jar a":                    "java -Durl=jdbc:postgresql://h/db?password=[hidden] -jar a",
		"node s.js --env=API_KEY=v-1":                                              "node s.js --env=API_KEY=[hidden]",
		"Server=h;Database=d;Password=v-1":                                         "Server=h;Database=d;Password=[hidden]",
		"redis-server --requirepass v-1":                                           "redis-server --requirepass [hidden]",
		"x --dbpass v-1":                                                           "x --dbpass [hidden]",
		"x --passphrase v-1 v-2 v-3 --port 3":                                      "x --passphrase [hidden] --port 3",
		"x --token=v-1&v-2":                                                        "x --token=[hidden]",
		"psql postgres://app:v/1@db/x":                                             "psql postgres://app:[hidden]@db/x",
		"env SECRET_KEY_BASE=v-1 rails s":                                          "env SECRET_KEY_BASE=[hidden] rails s",
		"x --session-secret /v1":                                                   "x --session-secret [hidden]",
		"curl -H 'X-Api-Key: v-1' h":                                               "curl -H 'X-Api-Key: [hidden]' h",
		`curl -d {"password":"v-1"} h`:                                             `curl -d {"password":[hidden]} h`,
		"curl -H X-Api-Key:v-1 h":                                                  "curl -H X-Api-Key:[hidden] h",
		"x --token 8842917733":                                                     "x --token [hidden]",
		"REDIS_AUTH=correcthorse x":                                                "REDIS_AUTH=[hidden] x",
		"psql postgres://app:42/x@db/x":                                            "psql postgres://app:[hidden]@db/x",
		"env AWS_SECRET_ACCESS_KEY=/bPxRfi/K7MDENGwJalrXUtnFEMIzzz x":              "env AWS_SECRET_ACCESS_KEY=[hidden] x",
		"vite --base http://[::1]:5173/@fs/":                                       "",
		"ffmpeg -i in.mp4 -pass 1 -f null /dev/null":                               "",
		"PWD=/app node s.js --key /certkey --token-file /run/t":                    "",
		"npm run auth:dev --issuer=http://auth:4000 --auth basic --max-token 4096": "",
		"/opt/1password:/usr/bin:/bin":                                             "",
		"vite --base http://h:80/@x/":                                              "",
		"x --password -v-1":                                                        "x --password [hidden]",
		"node s.js --region asia-southeast1 --auth none":                           "",
		"x basic typescript --sort-key name --bypass x":                            "",
		"x --auth ghp_abcdefghij0123456789":                                        "x --auth [hidden]",
		"node server.js --port=3000":                                               "",
		"node token-server.js --watch":                                             "",
		"vllm serve m --max-tokens 4096 --tokenizer slow":                          "",
		"serve --ssl-key server.key --key /etc/k":                                  "",
		"npm run dev -- --token --port 3":                                          "",
		"psql postgres://app@localhost/x":                                          "",
	} {
		if want == "" {
			want = in
		}
		if got := model.HideCredentials(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}
