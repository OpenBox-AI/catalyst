package celcheck

import "testing"

func TestExamplesParseAndRun(t *testing.T) {
	chk := mustCompile(t, `changed("example-backend/**") || command_matches("^npm (i|install)\\b") || added_matches("src/**", "console\\.log")`)
	res := RunExamples(chk, []Example{
		{Action: "Edit example-backend/src/app.ts", Expect: ExpectBlock},
		{Action: "Edit example-fe/src/app.tsx", Expect: ExpectAllow},
		{Action: "Bash: npm install left-pad", Expect: ExpectBlock},
		{Action: "Write src/a.ts: console.log(x)", Expect: ExpectBlock},
		{Action: "Delete example-backend/old.ts", Expect: ExpectBlock},
		{Action: "Rename example-backend/a.ts -> web/a.ts", Expect: ExpectBlock},
		{Action: "Read example-backend/README.md", Expect: ExpectAllow},
		{Action: "Edit example-fe/x.ts", Expect: ExpectBlock}, // the label is wrong
	})
	for i, r := range res[:7] {
		if !r.Agrees || r.Err != nil {
			t.Errorf("example %d %+v", i, r)
		}
	}
	if res[7].Agrees || res[7].Got != ExpectAllow {
		t.Fatalf("a wrong label must disagree: %+v", res[7])
	}
	if Disagreements(res) != 1 {
		t.Fatalf("disagreements = %d", Disagreements(res))
	}
}

func TestExamplesRefuseUnparseableActions(t *testing.T) {
	for _, a := range []string{"", "Edit", "Fly to the moon", "Edit /etc/passwd", "Rename a.ts"} {
		if _, err := ParseExample(a); err == nil {
			t.Errorf("ParseExample(%q) accepted", a)
		}
	}
	res := RunExamples(mustCompile(t, `changed("x/**")`), []Example{{Action: "Fly", Expect: ExpectBlock}})
	if res[0].Agrees || res[0].Err == nil {
		t.Fatalf("an unparseable example never agrees: %+v", res[0])
	}
}
