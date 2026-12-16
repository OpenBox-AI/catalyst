package shellcmd

import (
	"slices"
	"testing"
)

// The file tools beyond the shell's own redirects name the file or
// directory they write: an output flag, an output operand, a destination
// directory, or the paths a restore puts back.
func TestWritesFileTools(t *testing.T) {
	cases := []struct {
		cmd  string
		want []string
	}{
		{`sort -o out.txt in.txt`, []string{"write:/Users/dev/repo/out.txt"}},
		{`sort -uo out.txt in.txt`, []string{"write:/Users/dev/repo/out.txt"}},
		{`sort --output=/tmp/o in.txt`, []string{"write:/tmp/o"}},
		{`sort --out /tmp/o in.txt`, []string{"write:/tmp/o"}},
		{`sort -k 2 in.txt`, nil},
		{`uniq in.txt out.txt`, []string{"write:/Users/dev/repo/out.txt"}},
		{`uniq -f 1 in.txt`, nil},
		{`uniq -c in.txt`, nil},
		{`rsync -a src/ /srv/dst/`, []string{"write:/srv/dst"}},
		{`rsync a.txt host:/srv/a.txt`, nil},
		{`rsync --remove-source-files a.txt /tmp/`, []string{"write:/tmp", "delete:/Users/dev/repo/a.txt"}},
		{`rsync a.txt`, nil},
		{`ditto src /tmp/dst`, []string{"write:/tmp/dst"}},
		{`tar -xf a.tar -C /tmp/out`, []string{"write:/tmp/out"}},
		{`tar --extract --file a.tar --directory=/tmp/out`, []string{"write:/tmp/out"}},
		{`tar xzf a.tgz -C /tmp/out`, []string{"write:/tmp/out"}},
		{`tar -xf a.tar`, []string{"write:/Users/dev/repo"}},
		{`tar -xOf a.tar member`, nil},
		{`tar -cf /tmp/b.tar -C /etc hosts`, []string{"write:/tmp/b.tar"}},
		{`tar -tf a.tar`, nil},
		{`tar -cf /tmp/b.tar --remove-files a.txt b.txt`, []string{"write:/tmp/b.tar", "delete:/Users/dev/repo/a.txt", "delete:/Users/dev/repo/b.txt"}},
		{`tar -czf /tmp/b.tgz -C /srv --remove-files x`, []string{"write:/tmp/b.tgz", "delete:/srv/x"}},
		{`unzip a.zip -d /tmp/out`, []string{"write:/tmp/out"}},
		{`unzip -o a.zip`, []string{"write:/Users/dev/repo"}},
		{`unzip -l a.zip`, nil},
		{`unzip -p a.zip f`, nil},
		{`git checkout -- a.txt b.txt`, []string{"write:/Users/dev/repo/a.txt", "write:/Users/dev/repo/b.txt"}},
		{`git checkout HEAD~1 -- a.txt`, []string{"write:/Users/dev/repo/a.txt"}},
		{`git -C /srv/r checkout -- .`, []string{"write:/srv/r"}},
		{`git checkout HEAD a.txt`, []string{"write:/Users/dev/repo/HEAD", "write:/Users/dev/repo/a.txt"}},
		{`git checkout main`, nil},
		{`git checkout -b feature`, nil},
		{`git restore a.txt`, []string{"write:/Users/dev/repo/a.txt"}},
		{`git restore --source=HEAD~2 a.txt`, []string{"write:/Users/dev/repo/a.txt"}},
		{`git restore --staged a.txt`, nil},
		{`git restore --staged --worktree a.txt`, []string{"write:/Users/dev/repo/a.txt"}},
		{`perl -i fix.pl a.txt b.txt`, []string{"write:/Users/dev/repo/a.txt", "write:/Users/dev/repo/b.txt"}},
		{`perl fix.pl a.txt`, nil},
		{`awk -i inplace '{print}' a.txt`, []string{"write:/Users/dev/repo/a.txt"}},
		{`gawk -i inplace -f fix.awk a.txt n=1 b.txt`, []string{"write:/Users/dev/repo/a.txt", "write:/Users/dev/repo/b.txt"}},
		{`gawk --include=inplace '{print}' a.txt`, []string{"write:/Users/dev/repo/a.txt"}},
		{`awk '{print $1}' a.txt`, nil},
		{`cd "$D" && tar -xf a.tar`, []string{"unavailable"}},
		{`cd "$D" && sort -o out in`, []string{"unavailable"}},
		{`patch a.txt fix.patch`, []string{"unavailable"}},
		{`dd if=a of=~/out.img`, []string{"write:/Users/dev/out.img"}},
		{`cp --target-directory=~/d a`, []string{"write:/Users/dev/d"}},
		{`script -q out.log true`, []string{"write:/Users/dev/repo/out.log"}},
		{`script -a /tmp/t ls`, []string{"write:/tmp/t"}},
		{`script -q /dev/null ls`, nil},
		{`script -q -c ls /tmp/t`, []string{"write:/tmp/t"}},
		{`script -q`, nil},
		{`/usr/bin/time -o /tmp/t ls`, []string{"write:/tmp/t"}},
		{`/usr/bin/time --output=/tmp/t ls`, []string{"write:/tmp/t"}},
		{`env time -o/tmp/t ls`, []string{"write:/tmp/t"}},
		{`/usr/bin/time -o - ls`, []string{"write:/Users/dev/repo/-"}},
		// A value given as a word of its own is used whole, whatever it
		// starts with; flags cluster as getopt reads them.
		{`/usr/bin/time -o -/../x ls`, []string{"write:/Users/dev/repo/x"}},
		{`/usr/bin/time -o -/../../../.openbox/rules.json true`, []string{"write:/Users/.openbox/rules.json"}},
		{`command time -o -/../x ls`, []string{"write:/Users/dev/repo/x"}},
		{`/usr/bin/time -o -x ls`, []string{"write:/Users/dev/repo/-x"}},
		{`/usr/bin/time -o -oops ls`, []string{"write:/Users/dev/repo/-oops"}},
		{`/usr/bin/time -o-x ls`, []string{"write:/Users/dev/repo/-x"}},
		{`/usr/bin/time --output -/../x ls`, []string{"write:/Users/dev/repo/x"}},
		{`/usr/bin/time --output=-/../x ls`, []string{"write:/Users/dev/repo/x"}},
		{`/usr/bin/time --out /tmp/t ls`, []string{"write:/tmp/t"}},
		{`/usr/bin/time -ao /tmp/t ls`, []string{"write:/tmp/t"}},
		{`/usr/bin/time -po/tmp/t ls`, []string{"write:/tmp/t"}},
		{`/usr/bin/time -f %e -o /tmp/t ls`, []string{"write:/tmp/t"}},
		{`/usr/bin/time -fo /tmp/t ls`, nil},
		{`script -F -/../x log ls`, []string{"write:/Users/dev/repo/x", "write:/Users/dev/repo/log"}},
		{`script -q -c ls -O -/../x /tmp/t`, []string{"write:/Users/dev/repo/x", "write:/tmp/t"}},
		{`script -qc ls -t/tmp/tm /tmp/t`, []string{"write:/tmp/tm", "write:/tmp/t"}},
		{`script -cls /tmp/t`, []string{"write:/tmp/t"}},
		{`script --command=ls /tmp/t`, []string{"write:/tmp/t"}},
		{`script -E never -c ls /tmp/t`, []string{"write:/tmp/t"}},
		{`time ls`, nil},
		{`chflags uchg a.txt b.txt`, []string{"write:/Users/dev/repo/a.txt", "write:/Users/dev/repo/b.txt"}},
		{`chflags -R nouchg ~/d`, []string{"write:/Users/dev/d"}},
	}
	for _, c := range cases {
		ch, ok := writesOf(t, c.cmd)
		got := []string{"unavailable"}
		if ok {
			got = got[:0]
			for _, fc := range ch {
				got = append(got, fc.Op+":"+fc.Path)
			}
		}
		if !slices.Equal(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
			t.Errorf("%s\n got %q\nwant %q", c.cmd, got, c.want)
		}
	}
}
