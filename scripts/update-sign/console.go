package main

import (
	"errors"
	"fmt"
	"io"
	"strings"
)

const consoleMaxLine = 1024

// console is the one way update-sign talks to Nick: it writes to out and
// reads typed lines from in. Passphrases come only from here, never from
// argv or the environment (design §3.3, "No secrets on argv").
type console struct {
	in  io.Reader
	out io.Writer
	// readPassword, when set, reads a passphrase from the terminal with echo
	// off (main sets it when standard input is a terminal). Otherwise a
	// passphrase is one line of standard input.
	readPassword func() ([]byte, error)
}

// readLine reads one line from in, one byte at a time so nothing past the
// newline is buffered away from the next read. The caller wipes the result
// when it is a secret.
func (c console) readLine() ([]byte, error) {
	// Preallocated to the cap, so growing never leaves a partial copy of a
	// passphrase behind in an abandoned array.
	line := make([]byte, 0, consoleMaxLine)
	b := make([]byte, 1)
	for {
		n, err := c.in.Read(b)
		if n == 1 {
			if b[0] == '\n' {
				break
			}
			if len(line) >= consoleMaxLine {
				clear(line)
				return nil, errors.New("input line too long")
			}
			line = append(line, b[0])
		}
		if errors.Is(err, io.EOF) {
			if len(line) == 0 {
				return nil, io.ErrUnexpectedEOF
			}
			break
		}
		if err != nil {
			clear(line)
			return nil, err
		}
	}
	if n := len(line); n > 0 && line[n-1] == '\r' {
		line[n-1] = 0
		line = line[:n-1]
	}
	return line, nil
}

// confirm prints prompt and returns whether the typed line equals want.
func (c console) confirm(prompt, want string) (bool, error) {
	if _, err := fmt.Fprint(c.out, prompt); err != nil {
		return false, err
	}
	line, err := c.readLine()
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(line)) == want, nil
}

// secret prints prompt and reads a passphrase. The caller wipes it.
func (c console) secret(prompt string) ([]byte, error) {
	if _, err := fmt.Fprint(c.out, prompt); err != nil {
		return nil, err
	}
	if c.readPassword != nil {
		p, err := c.readPassword()
		_, _ = fmt.Fprintln(c.out) // only ends the prompt line echo left open
		if err != nil {
			clear(p)
			return nil, errors.New("could not read the passphrase from the terminal")
		}
		return p, nil
	}
	p, err := c.readLine()
	if err != nil {
		return nil, errors.New("could not read the passphrase from standard input")
	}
	return p, nil
}
