// Package cli implements the meow command-line dispatcher.
package cli

import (
	"fmt"
	"io"
)

// Version is set at build time with -ldflags "-X meow/internal/cli.Version=...".
var Version = "dev"

const usageText = `Usage: meow <command> [args]

meow - LEMP stack manager (Ubuntu, Debian, Rocky/Alma)

Setup
  install    install nginx, a database (MariaDB or MySQL) and PHP-FPM
  tune       size DB, PHP-FPM and nginx for this server's RAM/CPU
  php        show | set KEY=VALUE...   change PHP settings

Sites
  site       add | list | remove | fix | root

Apps
  pma        install | remove | attach DOMAIN
  composer   install
  wp         install DOMAIN
  laravel    new DOMAIN
  ssl        DOMAIN   free HTTPS certificate (Let's Encrypt)
  panel      install | remove | passwd

Info
  versions   list installable versions with LTS/EOL status
  update     fetch the latest meow-lemp
  version    print the installed version
  verify     check installed files against manifest.txt
  status     OS, services, sites and extras
  help       show this help

(not yet implemented in this build: every command except version and help)
`

// Run executes the CLI with args (excluding the program name) and returns the exit code.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, usageText)
		return 0
	}
	switch args[0] {
	case "version", "--version":
		fmt.Fprintf(stdout, "meow %s\n", Version)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return 0
	default:
		fmt.Fprint(stderr, usageText)
		return 1
	}
}
