// Modified by OpenBox AI in 2026: adapted for Catalyst.

package pwshscript

import (
	"strings"
)

// Extra valid-PowerShell lines covering the grammar areas of the review (§ = backtick).
var revExtraLines = []string{
	`Remove-Item C:\Users\$env:USERNAME\x`, `Remove-Item C:\a\$(Get-Date)\b`, `Remove-Item C:\a\${env:X}\b`,
	`Remove-Item C:\fo§o`, `Re§move-Item C:\x`, `Write-Output a§nb`, `Write-Output a§$b`, `Write-Output "§u{72}m"`, `Write-Output "§e[0m"`,
	`Write-Output "C:\$1\x"`, `Write-Output "a$?b"`, `Write-Output "cost: $5"`, `Write-Output "$"`, `Write-Output "a$ b"`,
	`Write-Output "${env:TEMP}\x"`, `Write-Output "a""b"`, `Write-Output 'a''b'`, `Write-Output "a§"b"`, `Write-Output "a§§b"`,
	`Write-Output "a$:b"`, `Write-Output "$x:y"`, `Write-Output "a$_b"`, `Write-Output "a$^b"`, `Write-Output "x$$"`,
	`Remove-Item “C:\x y”`, `Remove-Item ‘C:\x y’`, `Remove-Item „C:\x y“`, `Write-Host "a”; Remove-Item C:\x; "b"`,
	`Write-Host 'a’; Remove-Item C:\x; 'b'`, `Write-Output ‘it’’s’`, `Write-Output “say ””hi”””`,
	`Remove-Item C:\Users\'x y'\f`, `Remove-Item *.ps1`, `Remove-Item C:\x\*`, `Remove-Item */*`, `Remove-Item a"b c"d`,
	`Write-Output 0x10`, `Write-Output 1kb`, `Write-Output 1e3`, `Write-Output 1.5`, `Write-Output 10.0.0.1`, `Write-Output -1`,
	`Write-Output - 1`, `Get-Process -Id -1`, `Write-Output (1+2)`, `Write-Output ('a'+'b')`, `Write-Output 'a'+'b'`,
	`Write-Output a-b`, `Write-Output a -b`, `Write-Output -a:b`, `Write-Output -a: b`, `New-Item -Path: C:\x`,
	`New-Item -Path: -Name:child.txt`, `Get-ChildItem -Path:C:\x -Recurse`, `Get-ChildItem -Path:'C:\x y'`,
	`Get-ChildItem -Path:$env:TEMP\x`, `Get-ChildItem . -Recurse`, `git add .`, `git commit -m "msg" -- .`,
	`7z a out.zip C:\secret`, `7z.exe a out.zip C:\secret`, `cmd /c --% echo hi | Remove-Item C:\x`,
	`icacls --% C:\x /grant Everyone:F`, `cmd /c dir 2>&1 >> C:\out.txt`, `Get-Process *> C:\all.txt`,
	`Get-Process 3>&1 2>&1 > out.txt`, "ls §\n  -Recurse", `Get-Item x # comment ; Remove-Item y`, `Get-Item x <# c #> -Force`,
	`Get-Item a#b`, `Get-Item a<#b#>c`, `Get-Item --name x`, `Get-Item -- -x`, `& { Remove-Item C:\x }`, `. { Remove-Item C:\x }`,
	`& 'C:\Program Files\x.exe' -a`, `& $env:ComSpec /c del C:\x`, `switch -regex (Get-Item x) { 'a' { Remove-Item y } }`,
	`$h = @{ Path = 'C:\x' }; Remove-Item @h`, `Remove-Item -Path C:\x,C:\y`, `Remove-Item C:\x, C:\y`,
	`powershell -enc ZQBjAGgAbwA=`, `powershell -NoP -NonI -W Hidden -Exec Bypass -Enc ZQBjAGgAbwA=`, `powershell /c Remove-Item C:\x`,
	`powershell –Command Remove-Item C:\x`, `Get-Item —Path C:\x`, `'Remove-Item C:\x' | iex`, `Write-Output $x.y`, `Write-Output $x[0]`,
	`Write-Output $x-1`, `Write-Output a$x`, `Write-Output "a"b`, `Write-Output a"b"`, `Write-Output a'b'`, `Write-Output $x"a"`,
	`Write-Output $x'a'`, `Write-Output (Get-Date).Year`, `Write-Output $(1)x`, `Get-Content -Raw:$true x`,
	`Get-Content x | Out-File -FilePath C:\y -Encoding utf8`, `$x = Get-Item C:\x; Remove-Item $x`,
	`foreach ($f in Get-ChildItem) { Remove-Item $f }`, "Write-Output @'\nliteral $x\n'@", "Write-Output @\"\nexp $x\n\"@",
	"Write-Output @\"\nnot \"@ end\n\"@", "Write-Output @'\r\nabc\r\n'@", `Write-Output C:\x\[a]`, `Write-Output [a]b`,
	`Write-Output %USERPROFILE%\x`, `Write-Output a=b`, `Write-Output a,b`, `Write-Output @(1,2)`, `Write-Output !x`,
	`Write-Output ~\x`, `Write-Output ..\x`, `Write-Output .\x`, `Write-Output $true`, `Write-Output a:b`, `Write-Output :a`,
	`Write-Output \\server\share`, `Write-Output http://h/a?b=c&d`, `Write-Output a&b`, `Write-Output 'a' 'b'`,
	`Write-Output a{b}`, `Write-Output {a}`, `Write-Output a}b`, `Write-Output 1.txt`, `Write-Output 1-2`, `Write-Output 2>x`,
	`Remove-Item C:\x 2>$null`, `Write-Output a2>x`, `Copy-Item -Path:C:\a -Destination:C:\b`, `Copy-Item C:\a -Destination C:\b`,
	`iex "Remove-Item C:\x"`, `iex 'Remove-Item C:\x'`, `pwsh -c 'Remove-Item C:\x'`, `pwsh -Command "Remove-Item $env:TEMP"`,
	`Write-Output "a$(1)b"`, `Write-Output "a$($x.y)b"`, `Write-Output "a$x.y"`, `Write-Output "a$x[0]"`, `Write-Output "$($x)"`,
	`Write-Output "a§$(1)"`, `Write-Output "a§§$(1)"`, `Write-Output 'a$(1)'`, `Write-Output "a§u{0}b"`, `Write-Output "§0"`,
	`Write-Output a§ b`, `Write-Output "a§`, `Write-Output §"a§"`, `Write-Output §'a§'`, `Write-Output a§'b`,
	`Write-Output -Name:"x y"`, `Write-Output -Name:'x'`, `Write-Output -Name:$x`, `Write-Output -Name:(1)`, `Write-Output -Name:a,b`,
	// review 4 R4-2: comma/array arguments split element by element
	`Remove-Item C:\tmp\a,C:\Windows`, `Remove-Item -Path C:\tmp\a, C:\Windows -Recurse`,
	`Remove-Item -Path:C:\a,C:\b`, `Write-Output 'C:\tmp\a','C:\Windows'`,
	`Write-Output C:\a, 'C:\b', "C:\c"`, `Copy-Item C:\a,C:\Windows\System32\x.dll C:\dst`,
	// review 4 R4-1: a hashtable bareword key fused to = must not hide the value's commands
	`@{b=Remove-Item C:\x}`, `@{a=1;b=Remove-Item C:\x}`, `@{a= Remove-Item C:\x}`,
	`$h=@{a=1;b=Remove-Item C:\x}`, `@{a=1;b=(Remove-Item C:\x)}`, `@{a=1;b={Remove-Item C:\x}}`,
	`@{a=1;b=& rm C:\x}`, `@{a=1;b=iex 'Remove-Item C:\x'}`, `@{a=1;b=powershell -c Remove-Item C:\x}`,
	`Write-Output @{a=1;b=Remove-Item C:\x}`, `Remove-Item @{a=1;b=Remove-Item C:\x}`,
	`@{a =1}`, `@{a = 1}`, `@{'a'=Remove-Item C:\x}`, `@{"a"=Remove-Item C:\x}`, `@{1=Remove-Item C:\x}`,
	// review 5 R5-7: a control-flow hashtable value walks its commands, not "foreach"/"in"
	`@{a=foreach($i in Remove-Item C:\Windows){1}}`, `@{a=if($x){Remove-Item C:\y}}`,
	`@{a=while($x){Remove-Item C:\z}}`,
	// review 5 R5-10: after a comma a -word is a list element, not a parameter
	`Remove-Item a,-b`, `Remove-Item C:\a,-Recurse`,
}

func bq2(s string) string { return strings.ReplaceAll(s, "§", "`") }

type ovVal struct {
	S bool    `json:"s"`
	V string  `json:"v"`
	P string  `json:"p"`
	C *ovVal  `json:"c"`
	L []ovVal `json:"l"` // elements of a comma/array argument (review 4 R4-2)
}
type ovCmd struct {
	Name ovVal   `json:"name"`
	Els  []ovVal `json:"els"`
}
type ovLine struct {
	I    int     `json:"i"`
	Err  bool    `json:"err"`
	Cmds []ovCmd `json:"cmds"`
}
