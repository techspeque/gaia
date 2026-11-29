package gaia

// This file checks the published documentation for real identifiers:
// examples, fixtures and docs hold no real host names, accounts or
// credentials (ADR-0012 rule 7).

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// identifierPattern is a shape of real identifier the docs must not hold.
type identifierPattern struct {
	what string
	re   *regexp.Regexp
	// allowed reports whether a match is a placeholder, not a real one.
	allowed func(string) bool
}

var exampleEmail = regexp.MustCompile(`@example\.(com|org|net)$`)

// identifierPatterns are the shapes the tests plant and the docs refuse:
// tailnet names, tailnet (CGNAT) addresses, e-mail addresses, and provider,
// tailnet and cloud credentials with a real-looking body.
var identifierPatterns = []identifierPattern{
	{"tailnet name", regexp.MustCompile(`\b[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.ts\.net\b`), nil},
	{"tailnet address", regexp.MustCompile(`\b100\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\.[0-9]{1,3}\.[0-9]{1,3}\b`), nil},
	{"e-mail address", regexp.MustCompile(`[A-Za-z0-9._%+-]+@([A-Za-z0-9-]+\.)+[A-Za-z]{2,}`),
		func(m string) bool { return exampleEmail.MatchString(m) }},
	{"Anthropic or OpenAI key", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}`), nil},
	{"tailnet auth key", regexp.MustCompile(`\btskey-[a-z]+-[A-Za-z0-9_-]{8,}`), nil},
	{"GitHub token", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{16,}`), nil},
	{"AWS access key", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`), nil},
}

// realIdentifiers returns "WHAT: MATCH" for every real identifier in text.
func realIdentifiers(text string) []string {
	var out []string
	for _, p := range identifierPatterns {
		for _, m := range p.re.FindAllString(text, -1) {
			if p.allowed == nil || !p.allowed(m) {
				out = append(out, p.what+": "+m)
			}
		}
	}
	return out
}

// publishedDocs are README.md, SECURITY.md, CONTRIBUTING.md and every file
// under docs/.
func publishedDocs(t *testing.T) []string {
	t.Helper()
	files := []string{"README.md", "SECURITY.md", "CONTRIBUTING.md"}
	err := filepath.WalkDir("docs", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// TestDocsHoldNoRealIdentifiers: the published docs hold no identifier of
// any pattern, and each pattern catches a planted one while passing the
// placeholders the docs use.
func TestDocsHoldNoRealIdentifiers(t *testing.T) {
	for _, c := range []struct {
		text string
		real bool
	}{
		{"gaia node --host studio.tail4f2a9c.ts.net", true},
		{"dial tcp 100.101.7.12:443", true},
		{"--allow alice.smith@gmail.com", true},
		{"ANTHROPIC_API_KEY=sk-ant-api03-Xq9vR2mLk8Tz4wPb7NcY", true},
		{"OPENAI_API_KEY=sk-proj-4fG7hJ2kL9mN3pQ8rS1t", true},
		{"GAIA_AUTHKEY=tskey-auth-kQ7xT2mN9pR4", true},
		{"ghp_0123456789abcdefghijABCDEFGHIJ", true},
		{"ghp_0123456789abcdef", true},
		{"gho_0123456789abcdefg", true},
		{"ghs_0123456789abcdefgh", true},
		{"ghu_0123456789abcdefghi", true},
		{"ghp_0123456789abcde", false},
		{"AKIAIOSFODNN7EXAMPLE", true},
		{"GAIA_AUTHKEY=tskey-auth-… gaia host --tailnet --allow you@example.com", false},
		{"gaia run --node gaia-studio --profile claude-max", false},
		{"listen 127.0.0.1:41234, 192.168.1.10, 100.63.0.1, 100.128.0.1", false},
		{"sk-ant-… from claude setup-token", false},
	} {
		if got := realIdentifiers(c.text); (len(got) > 0) != c.real {
			t.Errorf("%q: found %q, want real=%v", c.text, got, c.real)
		}
	}

	for _, f := range publishedDocs(t) {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, hit := range realIdentifiers(string(b)) {
			t.Errorf("%s holds a real-looking %s", f, hit)
		}
	}
	if !strings.Contains(strings.Join(publishedDocs(t), " "), filepath.Join("docs", "providers.md")) {
		t.Error("docs/providers.md is not among the published docs")
	}
}
