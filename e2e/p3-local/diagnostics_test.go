package main

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

const (
	runTailLines = 60
	runTailBytes = 16 * 1024
)

// Every credential shape in isolation's logSecretPatterns shares conch_.
// Match the whole base64url run, including short or longer values, since a
// child can echo a malformed credential or embed one in a URL or shell command.
var diagnosticToken = regexp.MustCompile(regexp.QuoteMeta(schema.CredentialTokenPrefix) + `[A-Za-z0-9_-]+`)

// A build or command failure can also quote a URL or an authorization header.
var (
	// Everything between :// and the last @ before a space or slash: a
	// password may hold quotes, and Go quotes a bad URL whole in its errors.
	diagnosticUserinfo = regexp.MustCompile(`://[^/\s]*@`)
	diagnosticAuth     = regexp.MustCompile(`(?i)(\b(?:Bearer|Basic)[ \t]+)[A-Za-z0-9_./+=-]+`)
)

func runOutputTail(output string) string {
	output = diagnosticToken.ReplaceAllString(output, "[token]")
	output = diagnosticUserinfo.ReplaceAllString(output, "://[redacted]@")
	output = diagnosticAuth.ReplaceAllString(output, "${1}[redacted]")
	output = tailLines(strings.TrimRight(output, "\n"), runTailLines)
	if len(output) > runTailBytes {
		output = output[len(output)-runTailBytes:]
	}
	return output
}

func runOutput(stdout, stderr string) string {
	return fmt.Sprintf("stderr tail:\n%s\nstdout tail:\n%s", runOutputTail(stderr), runOutputTail(stdout))
}

func TestRunOutputTail(t *testing.T) {
	for _, prefix := range []string{
		schema.CredentialTokenPrefix, schema.RecoveryCodePrefix, schema.SignInLinkCodePrefix,
		schema.SetupTokenPrefix, schema.WSTicketPrefix, schema.InviteCodePrefix, schema.PendingLoginPrefix,
	} {
		token := prefix + strings.Repeat("a-_9", 11) + "A"
		out := runOutput("paste: "+token+"\n", "GET /app/?ticket="+token+"&step=2\n")
		want := "stderr tail:\nGET /app/?ticket=[token]&step=2\nstdout tail:\npaste: [token]"
		if out != want {
			t.Errorf("diagnostic output changed or retained a token with prefix %q", prefix)
		}
	}
	out := runOutputTail(strings.Repeat("old\n", 4) + strings.Repeat("line\n", runTailLines-1) + "p3-local: FAIL: connection refused\n")
	if strings.Contains(out, "old") || strings.Count(out, "\n") != runTailLines-1 || !strings.HasSuffix(out, "connection refused") {
		t.Error("the tail did not retain the last 60 lines")
	}
	out = runOutputTail(schema.CredentialTokenPrefix + strings.Repeat("x", runTailBytes) + "\nlast line\n")
	if out != "[token]\nlast line" {
		t.Error("the token must be redacted before the tail is truncated")
	}
	out = runOutputTail(strings.Repeat("z", runTailBytes+1) + "\nlast line\n")
	if len(out) != runTailBytes || !strings.HasSuffix(out, "last line") {
		t.Error("the tail did not apply the byte limit")
	}
	out = runOutputTail("Get https://user:pw@example.test/; Authorization: Basic dXNlcjpwdw==")
	if strings.Contains(out, "user:pw") || strings.Contains(out, "dXNlcjpwdw==") {
		t.Error("diagnostic output retained authentication material")
	}
	out = runOutputTail(`go: GOPROXY: parse "https://reader:synth'pa"ss@proxy.example:bad-port": invalid port`)
	if strings.Contains(out, "synth") || strings.Contains(out, "reader") {
		t.Error("diagnostic output retained a quoted URL password")
	}
}
