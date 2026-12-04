// Command meow is the LEMP stack manager.
package main

import (
	"os"

	"meow/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
