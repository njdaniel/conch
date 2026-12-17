// Command update-publish reads a signed desktop update tree and a runtime
// Cloudflare credential. It reports the previous Pages deployment and confirmed
// feed timestamps. It owns verification and publication of the complete static
// tree to the update host.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/njdaniel/conch/internal/updatekeys"
)

const (
	pagesAPI = "https://api.cloudflare.com/client/v4"
	hostURL  = "https://updates.conchvoice.com"
	project  = "conch-updates"
)

var (
	accountIDPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)
	bearerPattern    = regexp.MustCompile(`^[a-zA-Z0-9._~+/-]+=*$`)
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	err := run(ctx, os.Args[1:], os.Stdout)
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "update-publish: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("update-publish", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	tokenFile := flags.String("token-file", "", "path to the Cloudflare API token")
	if err := flags.Parse(args); err != nil || flags.NArg() != 1 {
		return errors.New("usage: update-publish [--token-file PATH] SIGNED-BUNDLE")
	}
	account := os.Getenv("CLOUDFLARE_ACCOUNT_ID")
	if !accountIDPattern.MatchString(account) {
		return errors.New("CLOUDFLARE_ACCOUNT_ID must be a 32-digit lowercase hex account ID")
	}
	token, err := loadToken(*tokenFile)
	if err != nil {
		return err
	}
	keys, err := updatekeys.Load()
	if err != nil {
		return errors.New("could not load committed update keys")
	}
	// Go's HTTP/2 debug logging can include Authorization headers.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment, Protocols: protocols,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 15 * time.Second}
	pages := newPages(client, pagesAPI, account, token)
	err = publish(ctx, pages, hostURL, flags.Arg(0), keys, time.Now, out)
	if err != nil {
		return errors.New(pages.redact(err.Error()))
	}
	return nil
}

func loadToken(file string) (string, error) {
	const maxTokenBytes = 4096
	token := os.Getenv("CLOUDFLARE_API_TOKEN")
	if file != "" {
		f, err := os.Open(file) // #nosec G304 -- explicit credential file selected by the operator.
		if err != nil {
			return "", errors.New("could not open Cloudflare token file")
		}
		defer func() { _ = f.Close() }()
		data, err := readBounded(f, maxTokenBytes)
		if err != nil {
			return "", errors.New("could not read Cloudflare token file")
		}
		token = string(data)
	}
	token = strings.TrimSpace(token)
	if len(token) > maxTokenBytes || !bearerPattern.MatchString(token) {
		return "", errors.New("provide a valid Cloudflare token through CLOUDFLARE_API_TOKEN or --token-file")
	}
	return token, nil
}
