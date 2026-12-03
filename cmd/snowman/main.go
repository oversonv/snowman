package main

import (
	"os"

	"github.com/oversonv/snowman"
)

func main() {
	os.Exit(snowman.RunCLI(os.Args[1:]))
}
