package main

import (
	"fmt"
	"os"
)

const version = "0.1.0-dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	fmt.Fprintln(os.Stderr, "usage: gam version")
	if len(os.Args) > 1 && os.Args[1] != "help" && os.Args[1] != "--help" {
		os.Exit(2)
	}
}
