// Command ordinary prints the file selflaunch would start and every flag
// that linking selflaunch registered. It starts nothing.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/openbox-ai/openbox-shift-left/internal/selflaunch"
)

func main() {
	path, err := selflaunch.Path()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(path)
	flag.VisitAll(func(f *flag.Flag) { fmt.Println(f.Name) })
}
