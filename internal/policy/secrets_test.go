package policy

import (
	"encoding/base64"
	"encoding/hex"
	"slices"
	"strings"
	"testing"
)

func TestScanDiffFindsPatternsOnAddedLines(t *testing.T) {
	token := "github_pat_" + strings.Repeat("A", 22)
	diff := strings.Join([]string{
		"diff --git a/x.go b/x.go",
		"--- a/x.go",
		"+++ b/x.go",
		"@@ -1,2 +1,3 @@",
		" package x",
		"+var t = \"" + token + "\"",
		" var y = 1",
		"",
	}, "\n")
	got := ScanDiff(diff, nil)
	want := []Finding{{Rule: "github-token", File: "x.go", Line: 2}}
	if !slices.Equal(got, want) {
		t.Fatalf("ScanDiff() = %+v, want %+v", got, want)
	}
}

func TestScanDiffIgnoresRemovedLinesAndCleanDiffs(t *testing.T) {
	diff := "+++ b/x.go\n@@ -1 +1 @@\n-sk-abcdefghijklmnopqrstuvwx\n+clean\n"
	if got := ScanDiff(diff, nil); len(got) != 0 {
		t.Fatalf("ScanDiff() = %+v, want no findings", got)
	}
}

func TestScanDiffTreatsPlusPlusPlusInsideHunkAsContent(t *testing.T) {
	// The added line's content is "++ <token>", so it reads as "+++ <token>".
	diff := "+++ b/x.go\n@@ -1 +1,2 @@\n keep\n+++ sk-abcdefghijklmnopqrstuvwx\n"
	got := ScanDiff(diff, nil)
	want := []Finding{{Rule: "sk-key", File: "x.go", Line: 2}}
	if !slices.Equal(got, want) {
		t.Fatalf("ScanDiff() = %+v, want %+v", got, want)
	}
}

func TestScanDiffFindsPrivateKeyAndTelegramToken(t *testing.T) {
	diff := "+++ b/k.txt\n@@ -0,0 +1,2 @@\n+-----BEGIN RSA PRIVATE KEY-----\n" +
		"+123456789:" + strings.Repeat("a", 35) + "\n"
	got := ScanDiff(diff, nil)
	want := []Finding{
		{Rule: "private-key", File: "k.txt", Line: 1},
		{Rule: "telegram-bot-token", File: "k.txt", Line: 2},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ScanDiff() = %+v, want %+v", got, want)
	}
}

func TestScanDiffFindsKnownSecretLiteralAndHex(t *testing.T) {
	const secret = "s3cret-value-123"
	diff := "+++ b/f.txt\n@@ -0,0 +1,2 @@\n+literal=" + secret +
		"\n+hex=" + hex.EncodeToString([]byte(secret)) + "\n"
	got := ScanDiff(diff, []string{secret})
	want := []Finding{
		{Rule: "known-secret-literal", File: "f.txt", Line: 1},
		{Rule: "known-secret-hex", File: "f.txt", Line: 2},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ScanDiff() = %+v, want %+v", got, want)
	}
}

func TestScanDiffFindsKnownSecretBase64AtEveryAlignment(t *testing.T) {
	const secret = "s3cret-value-123"
	for k := range 3 {
		// A prefix of length k puts the secret at byte offset k of a 3-byte group.
		blob := strings.Repeat("a", k) + secret + "tail"
		enc := base64.RawStdEncoding.EncodeToString([]byte(blob))
		diff := "+++ b/f.txt\n@@ -0,0 +1 @@\n+blob=" + enc + "\n"
		got := ScanDiff(diff, []string{secret})
		want := []Finding{{Rule: "known-secret-base64", File: "f.txt", Line: 1}}
		if !slices.Equal(got, want) {
			t.Fatalf("alignment %d: ScanDiff() = %+v, want %+v", k, got, want)
		}
	}
}

func TestKnownSecretNeedlesSkipsEmptySecret(t *testing.T) {
	if got := ScanDiff("+++ b/f.txt\n@@ -0,0 +1 @@\n+anything\n", []string{""}); len(got) != 0 {
		t.Fatalf("ScanDiff() with empty secret = %+v, want no findings", got)
	}
}
