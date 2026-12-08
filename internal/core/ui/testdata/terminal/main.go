// The installer PTY test runs this driver with a terminal attached to stdin.
package main

import (
	"errors"
	"fmt"
	"os"

	"meow/internal/core/ui"
)

func main() {
	p := &ui.Prompter{
		UI:       ui.New(ui.Options{Out: os.Stdout, Err: os.Stderr, TTY: true}),
		In:       os.Stdin,
		Getenv:   os.Getenv,
		Keyboard: true,
	}
	options := []ui.Option{{Value: "8.2", Label: "PHP 8.2"}, {Value: "8.3", Label: "PHP 8.3"}}
	versions, err := p.MultiChoose("PHP versions", "8.2", options)
	check(err)
	fmt.Printf("versions=%v\n", versions)
	version, err := p.Choose("PHP_DEFAULT", "Default PHP", "8.2", options)
	check(err)
	fmt.Printf("default=%s\n", version)
	install, err := p.Confirm("INSTALL", "Apply plan?")
	check(err)
	fmt.Printf("install=%v\n", install)
}

func check(err error) {
	if errors.Is(err, ui.ErrPromptCancelled) {
		fmt.Println("selection cancelled")
		os.Exit(0)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
