// Command candidate builds the six locked standalone CLI assets.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/candidate"
)

func main() {
	output := flag.String("out", "../dist/candidate", "new directory for unsigned candidates")
	flag.Parse()
	out, err := filepath.Abs(*output)
	if err == nil {
		err = candidate.Build(out)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("Built unsigned candidates:", out)
}
