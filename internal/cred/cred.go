// Package cred resolves the value behind a --cred argument. A credential is
// always named explicitly by the caller and is only ever sent where that
// command sends it; nothing here discovers a token on its own.
//
// A spec selects the source:
//
//	<name>        a credential stored in keeper (cnos) — the original behaviour
//	env:VAR       the value of environment variable VAR, read at use time
//	prompt        typed at the terminal with echo off, used for this run only
//	stdin         the first line of standard input (for pipes)
//	file:<path>   the trimmed contents of a file
//
// Only the spec is ever recorded (in a bundle's meta) — never the value — so a
// later update re-reads the variable, re-prompts, or re-reads keeper.
package cred

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode"

	"golang.org/x/term"

	"github.com/kitsyai/hey/internal/keeper"
)

const (
	Prompt = "prompt"
	Stdin  = "stdin"

	maxTokenBytes = 16 << 10
)

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Overridable for tests.
var (
	keeperGet            = keeper.Get
	readHidden           = terminalSecret
	stdin      io.Reader = os.Stdin
)

// Validate reports whether spec is well formed without reading any secret.
func Validate(spec string) error {
	switch {
	case spec == "", spec == Prompt, spec == Stdin:
		return nil
	case strings.HasPrefix(spec, "env:"):
		if !envName.MatchString(strings.TrimPrefix(spec, "env:")) {
			return fmt.Errorf("--cred %s: not a valid environment variable name", spec)
		}
		return nil
	case strings.HasPrefix(spec, "file:"):
		if strings.TrimPrefix(spec, "file:") == "" {
			return fmt.Errorf("--cred file: needs a path")
		}
		return nil
	case strings.Contains(spec, ":"):
		// A typo such as "evn:GH_TOKEN" must not silently become a keeper lookup.
		return fmt.Errorf("--cred %s: unknown credential source (use a keeper name, env:VAR, prompt, stdin or file:<path>)", spec)
	case strings.HasPrefix(spec, "-"):
		return fmt.Errorf("--cred needs a value (a keeper name, env:VAR, prompt, stdin or file:<path>)")
	}
	return nil
}

// Resolve returns the secret for spec. An empty spec means "no credential".
func Resolve(spec string) (string, error) {
	if err := Validate(spec); err != nil {
		return "", err
	}
	var value string
	switch {
	case spec == "":
		return "", nil
	case spec == Prompt:
		v, err := readHidden("token: ")
		if err != nil {
			return "", err
		}
		value = v
	case spec == Stdin:
		v, err := FirstLine(stdin)
		if err != nil {
			return "", fmt.Errorf("--cred stdin: %w", err)
		}
		value = v
	case strings.HasPrefix(spec, "env:"):
		name := strings.TrimPrefix(spec, "env:")
		value = os.Getenv(name)
		if strings.TrimSpace(value) == "" {
			return "", fmt.Errorf("--cred %s: environment variable %s is not set", spec, name)
		}
	case strings.HasPrefix(spec, "file:"):
		path := strings.TrimPrefix(spec, "file:")
		f, err := os.Open(path)
		if err != nil {
			return "", fmt.Errorf("--cred file: %w", err)
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, maxTokenBytes+1))
		if err != nil {
			return "", fmt.Errorf("--cred file: %w", err)
		}
		value = string(b)
	default:
		v, err := keeperGet(spec)
		if err != nil {
			return "", err
		}
		value = v
	}
	return Clean(value)
}

// Persisted is the spec to record for later updates. A piped value cannot be
// read again, so it is recorded as a prompt; a file is recorded by absolute
// path so an update works from any directory.
func Persisted(spec string) string {
	if spec == Stdin {
		return Prompt
	}
	if path, ok := strings.CutPrefix(spec, "file:"); ok {
		if abs, err := filepath.Abs(path); err == nil {
			return "file:" + abs
		}
	}
	return spec
}

// Clean trims a secret and refuses one that is empty or could not be a single
// HTTP header value (it is sent as "Authorization: Bearer <value>").
func Clean(value string) (string, error) {
	v := strings.TrimSpace(value)
	if v == "" {
		return "", fmt.Errorf("credential is empty")
	}
	if len(v) > maxTokenBytes {
		return "", fmt.Errorf("credential is too long")
	}
	for _, r := range v {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", fmt.Errorf("credential contains whitespace or control characters")
		}
	}
	return v, nil
}

// FirstLine reads one line (without its newline) from r.
func FirstLine(r io.Reader) (string, error) {
	sc := bufio.NewScanner(io.LimitReader(r, maxTokenBytes+2))
	sc.Buffer(make([]byte, 0, 4096), maxTokenBytes+2)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return "", err
		}
		return "", fmt.Errorf("no input")
	}
	return sc.Text(), nil
}

// ReadSecret asks for a secret without echoing it. The prompt goes to stderr
// and the answer comes from the controlling terminal, so it works even when
// stdin or stdout is redirected.
func ReadSecret(prompt string) (string, error) {
	v, err := readHidden(prompt)
	if err != nil {
		return "", err
	}
	return Clean(v)
}

func terminalSecret(prompt string) (string, error) {
	in := os.Stdin
	if !term.IsTerminal(int(in.Fd())) {
		name := "/dev/tty"
		if runtime.GOOS == "windows" {
			name = "CONIN$"
		}
		tty, err := os.OpenFile(name, os.O_RDWR, 0)
		if err != nil || !term.IsTerminal(int(tty.Fd())) {
			if err == nil {
				tty.Close()
			}
			return "", fmt.Errorf("no terminal to prompt on — use --cred env:VAR, --cred stdin or --cred file:<path>")
		}
		defer tty.Close()
		in = tty
	}
	// ReadPassword leaves echo off if the process is interrupted mid-read, so
	// put the terminal back before dying on Ctrl-C.
	fd := int(in.Fd())
	if state, err := term.GetState(fd); err == nil {
		interrupted := make(chan os.Signal, 1)
		signal.Notify(interrupted, os.Interrupt)
		done := make(chan struct{})
		defer func() { signal.Stop(interrupted); close(done) }()
		go func() {
			select {
			case <-interrupted:
				_ = term.Restore(fd, state)
				fmt.Fprintln(os.Stderr)
				os.Exit(130)
			case <-done:
			}
		}()
	}
	fmt.Fprint(os.Stderr, prompt)
	raw, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", fmt.Errorf("read token: %w", err)
	}
	value := string(raw)
	for i := range raw {
		raw[i] = 0
	}
	return value, nil
}
