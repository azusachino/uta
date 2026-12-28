package trilium

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/azusachino/uta/internal/cli"
)

type harness struct {
	baseDir string
	root    string
	home    string
	envVars map[string]string
	now     time.Time
}

func newHarness(t *testing.T, serverURL string) *harness {
	t.Helper()
	base := t.TempDir()
	h := &harness{
		baseDir: base,
		root:    filepath.Join(base, "root"),
		home:    filepath.Join(base, "home"),
		envVars: map[string]string{},
		now:     time.Date(2026, 12, 14, 9, 30, 0, 0, time.Local),
	}
	if err := os.MkdirAll(h.root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(h.home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.root, "platform.toml"), []byte("[host.probe]\nsystem = \"test\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if serverURL != "" {
		h.writeRootConfig(t, fmt.Sprintf("[trilium]\nurl = %q\n", serverURL))
	}
	return h
}

func (h *harness) writeRootConfig(t *testing.T, body string) {
	t.Helper()
	writeFile(t, filepath.Join(h.root, ".config", "uta", "uta.toml"), body)
}

func (h *harness) writeUserConfig(t *testing.T, body string) {
	t.Helper()
	writeFile(t, filepath.Join(h.home, ".config", "uta", "uta.toml"), body)
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) run(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	env := &cli.Env{
		Stdin:   strings.NewReader(stdin),
		Stdout:  &out,
		Stderr:  &errOut,
		RootDir: h.root,
		HomeDir: h.home,
		Now:     func() time.Time { return h.now },
		EnvVar:  func(name string) string { return h.envVars[name] },
	}
	cmd := Command(env)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs(args)
	err := cmd.Execute()
	code := cli.ExitOK
	if err != nil {
		if err.Error() != "" {
			fmt.Fprintf(&errOut, "uta: %v\n", err)
		}
		var exitErr *cli.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.Code
		} else {
			code = cli.ExitFail
		}
	}
	return code, out.String(), errOut.String()
}

func TestContentConversion(t *testing.T) {
	html, err := markdownToHTML("Hello **world**\n\n- one\n- two\n")
	if err != nil {
		t.Fatalf("markdownToHTML: %v", err)
	}
	if strings.HasSuffix(html, "\n") {
		t.Fatalf("markdownToHTML kept a trailing newline: %q", html)
	}
	for _, want := range []string{"<strong>world</strong>", "<li>one</li>", "<li>two</li>"} {
		if !strings.Contains(html, want) {
			t.Fatalf("markdownToHTML = %q, want %q", html, want)
		}
	}

	text := htmlToText(`<h1>Title</h1><p>first &amp; second</p><style>hidden</style><ul><li>one</li><li>two</li></ul>`)
	if strings.Contains(text, "hidden") {
		t.Fatalf("htmlToText kept style content: %q", text)
	}
	for _, want := range []string{"Title", "first & second", "one", "two"} {
		if !strings.Contains(text, want) {
			t.Fatalf("htmlToText = %q, want %q", text, want)
		}
	}
}

func TestSearchPlainAndJSON(t *testing.T) {
	var mu sync.Mutex
	var gotPath, gotQuery, gotLimit, gotParent, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.Path
		gotQuery = r.URL.Query().Get("search")
		gotLimit = r.URL.Query().Get("limit")
		gotParent = r.URL.Query().Get("ancestorNoteId")
		gotAuth = r.Header.Get("Authorization")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("search") == "none" {
			io.WriteString(w, `{"results":[]}`)
			return
		}
		io.WriteString(w, `{"results":[{"noteId":"n1","title":"Running plan","type":"text","dateCreated":"2026-12-01 10:00:00.000+0900","attributes":[{"type":"label","name":"status","value":"active"},{"type":"label","name":"inbox","value":""},{"type":"relation","name":"link","value":"x"}]}]}`)
	}))
	defer server.Close()

	h := newHarness(t, server.URL)
	h.envVars["TRILIUM_API_TOKEN"] = "tok-123"

	code, stdout, stderr := h.run(t, "", "search", "--limit", "2", "--parent", "abc", "running", "plan")
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	wantLine := "Running plan (n1) [#status=active, #inbox] -- 2026-12-01 10:00:00.000+0900\n"
	if stdout != wantLine {
		t.Fatalf("stdout = %q, want %q", stdout, wantLine)
	}
	mu.Lock()
	if gotPath != "/etapi/notes" || gotQuery != "running plan" || gotLimit != "2" || gotParent != "abc" || gotAuth != "tok-123" {
		t.Fatalf("request = path %q query %q limit %q parent %q auth %q", gotPath, gotQuery, gotLimit, gotParent, gotAuth)
	}
	mu.Unlock()

	code, stdout, stderr = h.run(t, "", "search", "--limit", "1", "--json", "running", "plan")
	if code != cli.ExitOK {
		t.Fatalf("json code=%d stderr=%q", code, stderr)
	}
	var decoded struct {
		Results []struct {
			NoteID string `json:"noteId"`
			Title  string `json:"title"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(stdout), &decoded); err != nil {
		t.Fatalf("json output %q: %v", stdout, err)
	}
	if len(decoded.Results) != 1 || decoded.Results[0].NoteID != "n1" || decoded.Results[0].Title != "Running plan" {
		t.Fatalf("decoded = %+v", decoded)
	}
	if !strings.HasPrefix(stdout, "{\n  \"results\"") {
		t.Fatalf("json was not indented: %q", stdout)
	}

	code, stdout, stderr = h.run(t, "", "search", "none")
	if code != cli.ExitOK || stdout != "no notes found\n" {
		t.Fatalf("empty search code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	code, _, stderr = h.run(t, "", "search", "--limit", "0", "x")
	if code != cli.ExitUsage || !strings.Contains(stderr, "trilium:bad-limit") {
		t.Fatalf("bad limit code=%d stderr=%q", code, stderr)
	}
}

func TestNoteGetPlainRawJSONAndAuth(t *testing.T) {
	var mu sync.Mutex
	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		mu.Unlock()
		switch r.URL.Path {
		case "/etapi/notes/n1":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"noteId":"n1","title":"Hello","type":"text","attributes":[{"type":"label","name":"inbox","value":""}]}`)
		case "/etapi/notes/n1/content":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<h1>Title</h1><p>first &amp; second</p>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	h := newHarness(t, server.URL)

	code, stdout, stderr := h.run(t, "", "note", "get", "n1")
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "Hello (n1, text) [#inbox]") || !strings.Contains(stdout, "Title") || !strings.Contains(stdout, "first & second") {
		t.Fatalf("stdout = %q", stdout)
	}
	if strings.Contains(stdout, "<p>") {
		t.Fatalf("plain output kept HTML: %q", stdout)
	}
	mu.Lock()
	if gotAuth != "" {
		t.Fatalf("auth header = %q, want empty when token env unset", gotAuth)
	}
	mu.Unlock()

	code, stdout, stderr = h.run(t, "", "note", "get", "--raw", "n1")
	if code != cli.ExitOK || stdout != `<h1>Title</h1><p>first &amp; second</p>` {
		t.Fatalf("raw code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = h.run(t, "", "note", "get", "--html", "n1")
	if code != cli.ExitOK || stdout != `<h1>Title</h1><p>first &amp; second</p>` {
		t.Fatalf("html code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	code, stdout, stderr = h.run(t, "", "note", "get", "--json", "n1")
	if code != cli.ExitOK {
		t.Fatalf("json code=%d stderr=%q", code, stderr)
	}
	var decoded struct {
		Note struct {
			NoteID string `json:"noteId"`
			Title  string `json:"title"`
		} `json:"note"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(stdout), &decoded); err != nil {
		t.Fatalf("json output %q: %v", stdout, err)
	}
	if decoded.Note.NoteID != "n1" || decoded.Note.Title != "Hello" || !strings.Contains(decoded.Content, "<h1>Title</h1>") {
		t.Fatalf("decoded = %+v", decoded)
	}

	code, _, stderr = h.run(t, "", "note", "get", "--json", "--raw", "n1")
	if code != cli.ExitUsage || !strings.Contains(stderr, "trilium:bad-flags") {
		t.Fatalf("bad flags code=%d stderr=%q", code, stderr)
	}
	code, _, stderr = h.run(t, "", "note", "get", "--json", "--html", "n1")
	if code != cli.ExitUsage || !strings.Contains(stderr, "trilium:bad-flags") {
		t.Fatalf("json+html code=%d stderr=%q", code, stderr)
	}

	// A configured token env is sent raw, as ETAPI expects.
	h.envVars["TRILIUM_API_TOKEN"] = "tok-abc"
	code, _, stderr = h.run(t, "", "note", "get", "--raw", "n1")
	if code != cli.ExitOK {
		t.Fatalf("token code=%d stderr=%q", code, stderr)
	}
	mu.Lock()
	if gotAuth != "tok-abc" {
		t.Fatalf("auth header = %q, want raw token", gotAuth)
	}
	mu.Unlock()
}

func TestDayAppend(t *testing.T) {
	var mu sync.Mutex
	var content string
	var requestedDates []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/etapi/calendar/days/"):
			requestedDates = append(requestedDates, strings.TrimPrefix(r.URL.Path, "/etapi/calendar/days/"))
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"noteId":"day1","title":"day","type":"text"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/etapi/notes/day1/content":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, content)
		case r.Method == http.MethodPut && r.URL.Path == "/etapi/notes/day1/content":
			body, _ := io.ReadAll(r.Body)
			content = string(body)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	h := newHarness(t, server.URL)
	h.now = time.Date(2026, 12, 14, 9, 30, 0, 0, time.Local)
	mu.Lock()
	content = "<p>existing</p>"
	mu.Unlock()

	code, stdout, stderr := h.run(t, "", "day", "append", "Hello", "**world**")
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if stdout != "appended to 2026-12-14 (day1), verified\n" {
		t.Fatalf("stdout = %q", stdout)
	}
	want := "<p>existing</p>\n<p><strong>09:30</strong></p>\n<p>Hello <strong>world</strong></p>"
	mu.Lock()
	if content != want {
		t.Fatalf("persisted content = %q, want %q", content, want)
	}
	if len(requestedDates) != 1 || requestedDates[0] != "2026-12-14" {
		t.Fatalf("requested dates = %v", requestedDates)
	}
	mu.Unlock()

	// stdin and --date
	code, stdout, stderr = h.run(t, "from stdin\n", "day", "append", "--date", "2026-12-01", "-")
	if code != cli.ExitOK {
		t.Fatalf("stdin code=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "appended to 2026-12-01 (day1), verified") {
		t.Fatalf("stdout = %q", stdout)
	}
	mu.Lock()
	if !strings.HasSuffix(content, "<p><strong>09:30</strong></p>\n<p>from stdin</p>") {
		t.Fatalf("content after stdin append = %q", content)
	}
	if len(requestedDates) != 2 || requestedDates[1] != "2026-12-01" {
		t.Fatalf("requested dates = %v", requestedDates)
	}
	mu.Unlock()

	code, stdout, stderr = h.run(t, "", "day", "append", "--json", "json entry")
	if code != cli.ExitOK {
		t.Fatalf("json code=%d stderr=%q", code, stderr)
	}
	var got struct {
		Date     string `json:"date"`
		NoteID   string `json:"noteId"`
		Verified bool   `json:"verified"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("json output %q: %v", stdout, err)
	}
	if got.Date != "2026-12-14" || got.NoteID != "day1" || !got.Verified {
		t.Fatalf("json = %+v", got)
	}

	code, _, stderr = h.run(t, "", "day", "append", "--date", "2026-13-40", "x")
	if code != cli.ExitUsage || !strings.Contains(stderr, "trilium:bad-date") {
		t.Fatalf("bad date code=%d stderr=%q", code, stderr)
	}
	code, _, stderr = h.run(t, "", "day", "append")
	if code != cli.ExitUsage || !strings.Contains(stderr, "trilium:empty-text") {
		t.Fatalf("empty text code=%d stderr=%q", code, stderr)
	}
}

func TestDayAppendVerificationMismatch(t *testing.T) {
	var mu sync.Mutex
	gets := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/etapi/calendar/days/2026-12-14":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"noteId":"day1","title":"day","type":"text"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/etapi/notes/day1/content":
			gets++
			if gets == 1 {
				io.WriteString(w, "")
				return
			}
			io.WriteString(w, "tampered")
		case r.Method == http.MethodPut && r.URL.Path == "/etapi/notes/day1/content":
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	h := newHarness(t, server.URL)
	code, _, stderr := h.run(t, "", "day", "append", "hello")
	if code != cli.ExitFail || !strings.Contains(stderr, "trilium:verify-failed") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

func TestImport(t *testing.T) {
	var mu sync.Mutex
	var gotPath, gotContentType, gotBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/import") {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotPath = r.URL.Path
		gotContentType = r.Header.Get("Content-Type")
		gotBody = string(body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"note":{"noteId":"new1","title":"Archive"},"branch":{"branchId":"b1"}}`)
	}))
	defer server.Close()

	h := newHarness(t, server.URL)
	archive := filepath.Join(t.TempDir(), "export.zip")
	if err := os.WriteFile(archive, []byte("PK-archive"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := h.run(t, "", "import", "--parent", "parent1", archive)
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if stdout != "imported Archive (new1) under parent1\n" {
		t.Fatalf("stdout = %q", stdout)
	}
	mu.Lock()
	if gotPath != "/etapi/notes/parent1/import" || gotContentType != "application/zip" || gotBody != "PK-archive" {
		t.Fatalf("request = path %q type %q body %q", gotPath, gotContentType, gotBody)
	}
	mu.Unlock()

	code, stdout, stderr = h.run(t, "PK-stdin", "import", "--json", "-")
	if code != cli.ExitOK {
		t.Fatalf("stdin code=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, `"noteId": "new1"`) {
		t.Fatalf("json stdout = %q", stdout)
	}
	mu.Lock()
	if gotPath != "/etapi/notes/root/import" || gotBody != "PK-stdin" {
		t.Fatalf("default parent request = path %q body %q", gotPath, gotBody)
	}
	mu.Unlock()

	empty := filepath.Join(t.TempDir(), "empty.zip")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = h.run(t, "", "import", empty)
	if code != cli.ExitUsage || !strings.Contains(stderr, "trilium:empty-archive") {
		t.Fatalf("empty archive code=%d stderr=%q", code, stderr)
	}
}

func TestExport(t *testing.T) {
	var mu sync.Mutex
	var gotPath, gotFormat string
	payload := []byte("PK-export")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/export") {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		gotPath = r.URL.Path
		gotFormat = r.URL.Query().Get("format")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/zip")
		w.Write(payload)
	}))
	defer server.Close()

	h := newHarness(t, server.URL)

	code, stdout, stderr := h.run(t, "", "export")
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if stdout != string(payload) {
		t.Fatalf("stdout = %q", stdout)
	}
	mu.Lock()
	if gotPath != "/etapi/notes/root/export" || gotFormat != "markdown" {
		t.Fatalf("request = path %q format %q", gotPath, gotFormat)
	}
	mu.Unlock()

	outPath := filepath.Join(t.TempDir(), "export.zip")
	code, stdout, stderr = h.run(t, "", "export", "n2", "--format", "html", "-o", outPath)
	if code != cli.ExitOK {
		t.Fatalf("file code=%d stderr=%q", code, stderr)
	}
	if want := fmt.Sprintf("exported n2 (html) to %s (%d bytes)\n", outPath, len(payload)); stdout != want {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
	data, err := os.ReadFile(outPath)
	if err != nil || string(data) != string(payload) {
		t.Fatalf("file = %q err=%v", data, err)
	}
	mu.Lock()
	if gotPath != "/etapi/notes/n2/export" || gotFormat != "html" {
		t.Fatalf("request = path %q format %q", gotPath, gotFormat)
	}
	mu.Unlock()

	code, _, stderr = h.run(t, "", "export", "--format", "bogus")
	if code != cli.ExitUsage || !strings.Contains(stderr, "trilium:bad-format") {
		t.Fatalf("bad format code=%d stderr=%q", code, stderr)
	}
}

func TestErrorsAndConfig(t *testing.T) {
	var mu sync.Mutex
	gotAuth := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"status":404,"code":"NOTE_NOT_FOUND","message":"note not found"}`)
	}))
	defer server.Close()

	h := newHarness(t, server.URL)
	code, _, stderr := h.run(t, "", "note", "get", "missing")
	if code != cli.ExitFail || !strings.Contains(stderr, "trilium:http") ||
		!strings.Contains(stderr, "HTTP 404") || !strings.Contains(stderr, "NOTE_NOT_FOUND") || !strings.Contains(stderr, "note not found") {
		t.Fatalf("http error code=%d stderr=%q", code, stderr)
	}

	t.Run("missing url", func(t *testing.T) {
		h := newHarness(t, "")
		code, _, stderr := h.run(t, "", "search", "x")
		if code != cli.ExitUsage || !strings.Contains(stderr, "trilium:no-url") || !strings.Contains(stderr, "[trilium] url") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("invalid url", func(t *testing.T) {
		h := newHarness(t, "")
		h.writeRootConfig(t, "[trilium]\nurl = \"ftp://trilium.example\"\n")
		code, _, stderr := h.run(t, "", "search", "x")
		if code != cli.ExitUsage || !strings.Contains(stderr, "trilium:bad-url") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("user layer config and token_env", func(t *testing.T) {
		h := newHarness(t, "")
		h.writeUserConfig(t, "[trilium]\nurl = \""+server.URL+"\"\ntoken_env = \"MY_TRILIUM_TOKEN\"\n")
		h.envVars["MY_TRILIUM_TOKEN"] = "user-token"
		code, _, _ := h.run(t, "", "note", "get", "missing")
		if code != cli.ExitFail {
			t.Fatalf("code=%d, want the HTTP 404 path to run", code)
		}
		mu.Lock()
		if gotAuth != "user-token" {
			t.Fatalf("auth header = %q, want the configured token env", gotAuth)
		}
		mu.Unlock()
	})

	t.Run("invalid net timeout", func(t *testing.T) {
		h := newHarness(t, server.URL)
		h.envVars["UTA_NET_TIMEOUT"] = "2 minutes"
		code, _, stderr := h.run(t, "", "search", "x")
		if code != cli.ExitUsage || !strings.Contains(stderr, "trilium:net-timeout") || !strings.Contains(stderr, "UTA_NET_TIMEOUT") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("unknown verb", func(t *testing.T) {
		h := newHarness(t, server.URL)
		code, _, stderr := h.run(t, "", "nope")
		if code != cli.ExitUsage || !strings.Contains(stderr, "cli:bad-args") || !strings.Contains(stderr, "unknown verb \"nope\"") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(100 * time.Millisecond)
			io.WriteString(w, `{"results":[]}`)
		}))
		defer slow.Close()
		h := newHarness(t, slow.URL)
		h.envVars["UTA_NET_TIMEOUT"] = "20ms"
		code, _, stderr := h.run(t, "", "search", "x")
		if code != cli.ExitFail || !strings.Contains(stderr, "trilium:timeout") || !strings.Contains(stderr, "timed out after 20ms") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})
}

func TestNoteUpdate(t *testing.T) {
	var mu sync.Mutex
	stored := "<p>old</p>"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/etapi/notes/n1/content":
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			stored = string(body)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/etapi/notes/n1/content":
			mu.Lock()
			value := stored
			mu.Unlock()
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, value)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	h := newHarness(t, server.URL)
	file := filepath.Join(t.TempDir(), "note.html")
	if err := os.WriteFile(file, []byte("<p>new</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := h.run(t, "", "note", "update", "n1", "--file", file)
	if code != cli.ExitOK || stdout != "updated n1, verified\n" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	mu.Lock()
	if stored != "<p>new</p>" {
		t.Fatalf("stored = %q", stored)
	}
	mu.Unlock()

	code, _, stderr = h.run(t, `<p>raw <b>html</b></p>`, "note", "update", "n1", "--html")
	if code != cli.ExitOK {
		t.Fatalf("html code=%d stderr=%q", code, stderr)
	}
	mu.Lock()
	if stored != `<p>raw <b>html</b></p>` {
		t.Fatalf("stored after --html = %q", stored)
	}
	mu.Unlock()
	code, _, stderr = h.run(t, "x", "note", "update", "n1", "--html", "--markdown")
	if code != cli.ExitUsage || !strings.Contains(stderr, "trilium:bad-flags") {
		t.Fatalf("html+markdown code=%d stderr=%q", code, stderr)
	}

	code, stdout, stderr = h.run(t, "Hello **x**\n", "note", "update", "n1", "--markdown", "--json")
	if code != cli.ExitOK {
		t.Fatalf("markdown code=%d stderr=%q", code, stderr)
	}
	tags := "<p>Hello <strong>x</strong></p>"
	mu.Lock()
	if stored != tags {
		t.Fatalf("stored = %q, want %q", stored, tags)
	}
	mu.Unlock()
	var got struct {
		NoteID   string `json:"noteId"`
		Bytes    int    `json:"bytes"`
		Verified bool   `json:"verified"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("json output %q: %v", stdout, err)
	}
	if got.NoteID != "n1" || got.Bytes != len(tags) || !got.Verified {
		t.Fatalf("json = %+v", got)
	}

	code, _, stderr = h.run(t, "", "note", "update", "n1")
	if code != cli.ExitUsage || !strings.Contains(stderr, "trilium:empty-content") {
		t.Fatalf("empty code=%d stderr=%q", code, stderr)
	}
	code, _, stderr = h.run(t, "", "note", "update", "n1", "--allow-empty")
	if code != cli.ExitOK {
		t.Fatalf("allow-empty code=%d stderr=%q", code, stderr)
	}
	mu.Lock()
	if stored != "" {
		t.Fatalf("stored after allow-empty = %q", stored)
	}
	mu.Unlock()
}

func TestNoteUpdateVerificationMismatch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusNoContent)
		case http.MethodGet:
			io.WriteString(w, "tampered")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	h := newHarness(t, server.URL)
	code, _, stderr := h.run(t, "hello", "note", "update", "n1")
	if code != cli.ExitFail || !strings.Contains(stderr, "trilium:verify-failed") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

func TestNoteCreate(t *testing.T) {
	var mu sync.Mutex
	var request map[string]any
	var stored string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/etapi/create-note":
			body, _ := io.ReadAll(r.Body)
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Errorf("create request body %q: %v", body, err)
			}
			mu.Lock()
			request = payload
			stored, _ = payload["content"].(string)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"note":{"noteId":"new1","title":"My note"},"branch":{"branchId":"b1"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/etapi/notes/new1/content":
			mu.Lock()
			value := stored
			mu.Unlock()
			io.WriteString(w, value)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	h := newHarness(t, server.URL)
	file := filepath.Join(t.TempDir(), "note.html")
	if err := os.WriteFile(file, []byte("<p>hello</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := h.run(t, "", "note", "create", "parent1", "--title", "My note", "--file", file)
	if code != cli.ExitOK || stdout != "created My note (new1) under parent1\n" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	mu.Lock()
	if request["parentNoteId"] != "parent1" || request["title"] != "My note" || request["type"] != "text" || request["content"] != "<p>hello</p>" {
		t.Fatalf("create request = %+v", request)
	}
	mu.Unlock()

	code, stdout, stderr = h.run(t, "Hi **there**", "note", "create", "parent2", "--title", "Md", "--markdown", "--json")
	if code != cli.ExitOK {
		t.Fatalf("markdown code=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, `"noteId": "new1"`) {
		t.Fatalf("json stdout = %q", stdout)
	}
	mu.Lock()
	if stored != "<p>Hi <strong>there</strong></p>" {
		t.Fatalf("stored = %q", stored)
	}
	mu.Unlock()

	code, _, stderr = h.run(t, `<p>raw <i>html</i></p>`, "note", "create", "parent3", "--title", "Raw", "--html")
	if code != cli.ExitOK {
		t.Fatalf("html code=%d stderr=%q", code, stderr)
	}
	mu.Lock()
	if stored != `<p>raw <i>html</i></p>` {
		t.Fatalf("stored after --html = %q", stored)
	}
	mu.Unlock()
	code, _, stderr = h.run(t, "x", "note", "create", "parent3", "--title", "Raw", "--html", "--markdown")
	if code != cli.ExitUsage || !strings.Contains(stderr, "trilium:bad-flags") {
		t.Fatalf("html+markdown code=%d stderr=%q", code, stderr)
	}

	code, _, stderr = h.run(t, "", "note", "create", "parent1")
	if code != cli.ExitUsage || !strings.Contains(stderr, "trilium:bad-title") {
		t.Fatalf("missing title code=%d stderr=%q", code, stderr)
	}
}

func TestNoteAppend(t *testing.T) {
	var mu sync.Mutex
	stored := "<p>old</p>"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/etapi/notes/n1/content":
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			stored = string(body)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/etapi/notes/n1/content":
			mu.Lock()
			value := stored
			mu.Unlock()
			io.WriteString(w, value)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	h := newHarness(t, server.URL)
	code, stdout, stderr := h.run(t, "", "note", "append", "n1", "tail")
	if code != cli.ExitOK || stdout != "appended to n1, verified\n" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	mu.Lock()
	if stored != "<p>old</p>\ntail" {
		t.Fatalf("stored = %q", stored)
	}
	mu.Unlock()

	code, stdout, stderr = h.run(t, "More **text**", "note", "append", "n1", "--markdown", "-", "--json")
	if code != cli.ExitOK {
		t.Fatalf("markdown code=%d stderr=%q", code, stderr)
	}
	var got struct {
		NoteID   string `json:"noteId"`
		Bytes    int    `json:"bytes"`
		Verified bool   `json:"verified"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("json output %q: %v", stdout, err)
	}
	expected := "<p>old</p>\ntail\n<p>More <strong>text</strong></p>"
	mu.Lock()
	if stored != expected {
		t.Fatalf("stored = %q", stored)
	}
	mu.Unlock()
	if got.NoteID != "n1" || got.Bytes != len(expected) || !got.Verified {
		t.Fatalf("json = %+v", got)
	}

	code, _, stderr = h.run(t, "<span>raw</span>", "note", "append", "n1", "--html")
	if code != cli.ExitOK {
		t.Fatalf("html code=%d stderr=%q", code, stderr)
	}
	mu.Lock()
	if stored != expected+"\n<span>raw</span>" {
		t.Fatalf("stored after --html = %q", stored)
	}
	mu.Unlock()
	code, _, stderr = h.run(t, "x", "note", "append", "n1", "--html", "--markdown")
	if code != cli.ExitUsage || !strings.Contains(stderr, "trilium:bad-flags") {
		t.Fatalf("html+markdown code=%d stderr=%q", code, stderr)
	}

	code, _, stderr = h.run(t, "", "note", "append", "n1")
	if code != cli.ExitUsage || !strings.Contains(stderr, "trilium:empty-text") {
		t.Fatalf("empty code=%d stderr=%q", code, stderr)
	}
}

func TestDayAppendHTML(t *testing.T) {
	var mu sync.Mutex
	var content string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/etapi/calendar/days/"):
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"noteId":"day1","title":"day","type":"text"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/etapi/notes/day1/content":
			io.WriteString(w, content)
		case r.Method == http.MethodPut && r.URL.Path == "/etapi/notes/day1/content":
			body, _ := io.ReadAll(r.Body)
			content = string(body)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	h := newHarness(t, server.URL)
	h.now = time.Date(2026, 12, 14, 9, 30, 0, 0, time.Local)
	code, _, stderr := h.run(t, `<p>raw <em>html</em></p>`, "day", "append", "--html")
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	mu.Lock()
	if !strings.Contains(content, "<p><strong>09:30</strong></p>\n<p>raw <em>html</em></p>") {
		t.Fatalf("content = %q, want raw entry", content)
	}
	mu.Unlock()
}
