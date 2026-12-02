package main

import (
	"os"

	"github.com/gbrlmza/mcpbridge/internal/cli"
)

func main() {
	os.Exit(cli.Execute(os.Args[1:]))
}
