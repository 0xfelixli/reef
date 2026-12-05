package main

import (
	"fmt"
	"os"

	"github.com/0xfelixli/reef/internal/cli"
)

func main() {
	if err := cli.NewRootCmd().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
