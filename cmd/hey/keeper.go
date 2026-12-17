package main

import (
	"fmt"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/kitsyai/hey/internal/cred"
	"github.com/kitsyai/hey/internal/keeper"
)

// cmdKeeper is the credentials module: hey keeper auth|ls|rm. Secrets are
// named and used only when a command names one (buddy passes --cred <name>).
func cmdKeeper(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: hey keeper <auth|ls|rm> ...")
	}
	switch args[0] {
	case "auth":
		return keeperAuth(args[1:])
	case "ls", "list":
		return keeper.List()
	case "rm", "delete":
		if len(args) != 2 {
			return fmt.Errorf("usage: hey keeper rm <name>")
		}
		return keeper.Remove(args[1])
	default:
		return fmt.Errorf("unknown keeper subcommand %q (use auth|ls|rm)", args[0])
	}
}

// keeperAuth stores a named credential. With no --token/--token-file it asks
// at the terminal with echo off, or reads one line when stdin is a pipe. Avoid
// --token: a token typed on the command line lands in shell history.
func keeperAuth(args []string) error {
	var name, token, tokenFile string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--name", "--token", "--token-file":
			if i+1 >= len(args) {
				return fmt.Errorf("%s needs a value", args[i])
			}
			switch args[i] {
			case "--name":
				name = args[i+1]
			case "--token":
				token = args[i+1]
			case "--token-file":
				tokenFile = args[i+1]
			}
			i++
		default:
			return fmt.Errorf("unknown flag %q", args[i])
		}
	}
	if name == "" {
		return fmt.Errorf("hey keeper auth needs --name <name> (e.g. gh-heypkv)")
	}
	if token == "" && tokenFile != "" {
		b, err := os.ReadFile(tokenFile)
		if err != nil {
			return err
		}
		token = strings.TrimSpace(string(b))
	}
	if token == "" {
		var err error
		if term.IsTerminal(int(os.Stdin.Fd())) {
			token, err = cred.ReadSecret(fmt.Sprintf("token for %q (hidden): ", name))
		} else {
			token, err = cred.FirstLine(os.Stdin)
		}
		if err != nil {
			return fmt.Errorf("no token provided (%v) — type it at the prompt, pipe it on stdin, or use --token-file <path>", err)
		}
	}
	token, err := cred.Clean(token)
	if err != nil {
		return err
	}
	if err := keeper.Set(name, token); err != nil {
		return err
	}
	fmt.Printf("stored credential %q\n", name)
	return nil
}
