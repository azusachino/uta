// Package trilium implements `uta trilium`: the small set of ETAPI verbs the
// workstation needs to read and append to TriliumNext notes. The instance URL
// and token environment variable come from the [trilium] table in uta.toml;
// writes are limited to appending a day note entry and importing an archive.
package trilium

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/config"
	"github.com/azusachino/uta/internal/sys"
	"github.com/spf13/cobra"
)

var datePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// note is the subset of an ETAPI note the verbs read. --json passes the raw
// ETAPI body through, so fields not listed here are still available there.
type note struct {
	NoteID      string      `json:"noteId"`
	Title       string      `json:"title"`
	Type        string      `json:"type"`
	Mime        string      `json:"mime"`
	DateCreated string      `json:"dateCreated"`
	Attributes  []attribute `json:"attributes"`
}

type attribute struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

type searchResponse struct {
	Results []note `json:"results"`
}

type noteWithBranch struct {
	Note note `json:"note"`
}

// Command builds `uta trilium`.
func Command(env *cli.Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "trilium",
		Short: "Read and append TriliumNext notes through ETAPI",
		Long: `Read and append TriliumNext notes through ETAPI.

The instance comes from [trilium] url in uta.toml, and its ETAPI token from the
environment variable named by [trilium] token_env (default TRILIUM_API_TOKEN).
An unset token sends no Authorization header, which an instance with
authentication disabled accepts.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 0 {
				return c.Help()
			}
			return badArgs(env, "unknown verb %q; available verbs: day, note, search, import, export", args[0])
		},
	}
	cmd.AddCommand(dayCommand(env))
	cmd.AddCommand(noteCommand(env))
	cmd.AddCommand(searchCommand(env))
	cmd.AddCommand(importCommand(env))
	cmd.AddCommand(exportCommand(env))
	return cmd
}

func dayCommand(env *cli.Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "day",
		Short: "Work with date-addressed journal notes",
		Args:  cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 0 {
				return c.Help()
			}
			return badArgs(env, "unknown verb %q; available verbs: append", args[0])
		},
	}
	cmd.AddCommand(dayAppendCommand(env))
	return cmd
}

func dayAppendCommand(env *cli.Env) *cobra.Command {
	var (
		date   string
		asJSON bool
	)
	cmd := &cobra.Command{
		Use:   "append [text|-]",
		Short: "Append a timestamped entry to a day note",
		Long: `Append a timestamped Markdown entry to a date-addressed day note.

The day note is created when it does not exist. With no text, or with "-", the
entry is read from stdin. The date defaults to today's local date.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			text := strings.Join(args, " ")
			if len(args) == 0 || (len(args) == 1 && args[0] == "-") {
				data, err := io.ReadAll(env.Stdin)
				if err != nil {
					return &cli.ExitError{Code: cli.ExitFail, Err: fmt.Errorf("trilium:stdin: %w", err)}
				}
				text = string(data)
			}
			if strings.TrimSpace(text) == "" {
				return &cli.ExitError{
					Code: cli.ExitUsage,
					Err:  errors.New("trilium:empty-text: append needs entry text on the command line or stdin"),
				}
			}

			now := env.Clock()
			if date == "" {
				date = now.Format("2006-01-02")
			}
			if err := validateDate(date); err != nil {
				return &cli.ExitError{Code: cli.ExitUsage, Err: fmt.Errorf("trilium:bad-date: %w", err)}
			}

			fragment, err := markdownToHTML(text)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: fmt.Errorf("trilium:render: %w", err)}
			}
			entry := fmt.Sprintf("<p><strong>%s</strong></p>\n%s", now.Format("15:04"), fragment)

			client, err := resolveClient(env)
			if err != nil {
				return err
			}
			call, err := newCallContext(c.Context(), env, sys.NetworkRequest)
			if err != nil {
				return err
			}
			defer call.close()

			rawDay, err := client.GetDayNote(call.ctx, date)
			if err != nil {
				return call.fail("get day note", err)
			}
			var day note
			if err := decodeJSON(rawDay, &day, "get day note"); err != nil {
				return err
			}

			existingBytes, _, err := client.GetNoteContent(call.ctx, day.NoteID)
			if err != nil {
				return call.fail("get day note content", err)
			}
			updated := entry
			if existing := string(existingBytes); existing != "" {
				updated = existing + "\n" + entry
			}
			if err := client.PutNoteContent(call.ctx, day.NoteID, updated); err != nil {
				return call.fail("update day note content", err)
			}
			persisted, _, err := client.GetNoteContent(call.ctx, day.NoteID)
			if err != nil {
				return call.fail("verify day note content", err)
			}
			if string(persisted) != updated {
				return &cli.ExitError{
					Code: cli.ExitFail,
					Err:  fmt.Errorf("trilium:verify-failed: wrote %s but the persisted content does not match what was sent", day.NoteID),
				}
			}

			if asJSON {
				return cli.WriteJSON(env.Stdout, struct {
					Date     string `json:"date"`
					NoteID   string `json:"noteId"`
					Verified bool   `json:"verified"`
				}{Date: date, NoteID: day.NoteID, Verified: true})
			}
			fmt.Fprintf(env.Stdout, "appended to %s (%s), verified\n", date, day.NoteID)
			return nil
		},
	}
	cmd.Flags().StringVar(&date, "date", "", "day note date in YYYY-MM-DD (default today)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print one JSON object")
	return cmd
}

func noteCommand(env *cli.Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "note",
		Short: "Read one note",
		Args:  cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 0 {
				return c.Help()
			}
			return badArgs(env, "unknown verb %q; available verbs: get", args[0])
		},
	}
	cmd.AddCommand(noteGetCommand(env))
	return cmd
}

func noteGetCommand(env *cli.Env) *cobra.Command {
	var (
		asJSON bool
		raw    bool
	)
	cmd := &cobra.Command{
		Use:   "get <noteId>",
		Short: "Read a note's metadata and content",
		Long: `Read one note's metadata and content by noteId.

A text note's stored HTML is rendered as plain text by default. --raw prints the
stored content exactly as Trilium returns it, and --json prints the metadata and
content together.`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if asJSON && raw {
				return &cli.ExitError{
					Code: cli.ExitUsage,
					Err:  errors.New("trilium:bad-flags: --json and --raw cannot be combined"),
				}
			}
			client, err := resolveClient(env)
			if err != nil {
				return err
			}
			call, err := newCallContext(c.Context(), env, sys.NetworkRequest)
			if err != nil {
				return err
			}
			defer call.close()

			noteID := args[0]
			rawNote, err := client.GetNote(call.ctx, noteID)
			if err != nil {
				return call.fail("get note", err)
			}
			var n note
			if err := decodeJSON(rawNote, &n, "get note"); err != nil {
				return err
			}
			content, contentType, err := client.GetNoteContent(call.ctx, noteID)
			if err != nil {
				return call.fail("get note content", err)
			}

			if asJSON {
				return cli.WriteJSON(env.Stdout, struct {
					Note    json.RawMessage `json:"note"`
					Content string          `json:"content"`
				}{Note: json.RawMessage(rawNote), Content: string(content)})
			}
			if raw {
				if _, err := env.Stdout.Write(content); err != nil {
					return &cli.ExitError{Code: cli.ExitFail, Err: err}
				}
				return nil
			}

			fmt.Fprintln(env.Stdout, formatNoteHeader(n))
			text := string(content)
			if n.Type == "text" || strings.Contains(contentType, "text/html") {
				text = htmlToText(text)
			}
			if text != "" {
				fmt.Fprintln(env.Stdout)
				fmt.Fprintln(env.Stdout, text)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print one JSON object")
	cmd.Flags().BoolVar(&raw, "raw", false, "print the stored content without rendering")
	return cmd
}

func searchCommand(env *cli.Env) *cobra.Command {
	var (
		limit  int
		parent string
		asJSON bool
	)
	cmd := &cobra.Command{
		Use:   "search <query>",
		Short: "Search notes by text or attribute",
		Long: `Search notes with Trilium's query language, for example "running plan"
or "#inbox" or "#status=active". Multiple arguments are joined into one query.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if limit <= 0 {
				return &cli.ExitError{
					Code: cli.ExitUsage,
					Err:  fmt.Errorf("trilium:bad-limit: --limit must be positive, got %d", limit),
				}
			}
			client, err := resolveClient(env)
			if err != nil {
				return err
			}
			call, err := newCallContext(c.Context(), env, sys.NetworkRequest)
			if err != nil {
				return err
			}
			defer call.close()

			params := url.Values{}
			params.Set("search", strings.Join(args, " "))
			params.Set("limit", strconv.Itoa(limit))
			if parent != "" {
				params.Set("ancestorNoteId", parent)
			}
			raw, err := client.Search(call.ctx, params)
			if err != nil {
				return call.fail("search", err)
			}
			if asJSON {
				return writeRawJSON(env.Stdout, raw)
			}
			var resp searchResponse
			if err := decodeJSON(raw, &resp, "search"); err != nil {
				return err
			}
			if len(resp.Results) == 0 {
				fmt.Fprintln(env.Stdout, "no notes found")
				return nil
			}
			for _, n := range resp.Results {
				fmt.Fprintln(env.Stdout, formatNoteLine(n))
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 20, "maximum results to print")
	cmd.Flags().StringVar(&parent, "parent", "", "search only under this ancestor noteId")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the ETAPI search response as JSON")
	return cmd
}

func importCommand(env *cli.Env) *cobra.Command {
	var (
		parent string
		asJSON bool
	)
	cmd := &cobra.Command{
		Use:   "import <archive.zip|->",
		Short: "Import a ZIP archive into a note",
		Long: `Import a ZIP archive into a parent note through ETAPI.

The archive is sent as-is; use "-" to read it from stdin. The parent defaults to
the document root.`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			var (
				data []byte
				err  error
			)
			if args[0] == "-" {
				data, err = io.ReadAll(env.Stdin)
				if err != nil {
					return &cli.ExitError{Code: cli.ExitFail, Err: fmt.Errorf("trilium:stdin: %w", err)}
				}
			} else {
				data, err = os.ReadFile(args[0])
				if err != nil {
					return &cli.ExitError{Code: cli.ExitUsage, Err: fmt.Errorf("trilium:read: %w", err)}
				}
			}
			if len(data) == 0 {
				return &cli.ExitError{Code: cli.ExitUsage, Err: errors.New("trilium:empty-archive: archive is empty")}
			}

			client, err := resolveClient(env)
			if err != nil {
				return err
			}
			call, err := newCallContext(c.Context(), env, sys.NetworkTransfer)
			if err != nil {
				return err
			}
			defer call.close()

			raw, err := client.Import(call.ctx, parent, data)
			if err != nil {
				return call.fail("import archive", err)
			}
			if asJSON {
				return writeRawJSON(env.Stdout, raw)
			}
			var result noteWithBranch
			if err := decodeJSON(raw, &result, "import archive"); err != nil {
				return err
			}
			fmt.Fprintf(env.Stdout, "imported %s (%s) under %s\n", result.Note.Title, result.Note.NoteID, parent)
			return nil
		},
	}
	cmd.Flags().StringVar(&parent, "parent", "root", "parent noteId to import under")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the ETAPI import response as JSON")
	return cmd
}

func exportCommand(env *cli.Env) *cobra.Command {
	var (
		format string
		output string
	)
	cmd := &cobra.Command{
		Use:   "export [noteId]",
		Short: "Export a note subtree as a ZIP archive",
		Long: `Export a note subtree as a ZIP archive through ETAPI.

The note defaults to "root", which exports the whole document. The archive is
written to stdout unless -o names a file; "-" also means stdout.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			switch format {
			case "html", "markdown", "share":
			default:
				return &cli.ExitError{
					Code: cli.ExitUsage,
					Err:  fmt.Errorf("trilium:bad-format: format must be html, markdown or share, got %q", format),
				}
			}
			noteID := "root"
			if len(args) == 1 {
				noteID = args[0]
			}

			client, err := resolveClient(env)
			if err != nil {
				return err
			}
			call, err := newCallContext(c.Context(), env, sys.NetworkTransfer)
			if err != nil {
				return err
			}
			defer call.close()

			data, err := client.Export(call.ctx, noteID, format)
			if err != nil {
				return call.fail("export subtree", err)
			}
			if output == "" || output == "-" {
				if _, err := env.Stdout.Write(data); err != nil {
					return &cli.ExitError{Code: cli.ExitFail, Err: err}
				}
				return nil
			}
			if err := os.WriteFile(output, data, 0o644); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: fmt.Errorf("trilium:write: %w", err)}
			}
			fmt.Fprintf(env.Stdout, "exported %s (%s) to %s (%d bytes)\n", noteID, format, output, len(data))
			return nil
		},
	}
	cmd.Flags().StringVar(&format, "format", "markdown", "export format: html, markdown or share")
	cmd.Flags().StringVarP(&output, "output", "o", "", "write the archive to this file instead of stdout")
	return cmd
}

func resolveClient(env *cli.Env) (*Client, error) {
	home, err := env.Home()
	if err != nil {
		return nil, &cli.ExitError{Code: cli.ExitUsage, Err: err}
	}
	root := ""
	if found, err := env.Root(); err == nil {
		root = found
	} else if env.RootDir != "" {
		return nil, err
	}
	settings, err := config.Load(home, env.Getenv("XDG_CONFIG_HOME"), root)
	if err != nil {
		return nil, &cli.ExitError{Code: cli.ExitUsage, Err: fmt.Errorf("trilium:config: %w", err)}
	}
	if strings.TrimSpace(settings.Trilium.URL) == "" {
		return nil, &cli.ExitError{
			Code: cli.ExitUsage,
			Err:  errors.New("trilium:no-url: no [trilium] url configured in uta.toml: set it to the Trilium base URL"),
		}
	}
	token := ""
	if name := settings.Trilium.TokenEnv; name != "" {
		token = strings.TrimSpace(env.Getenv(name))
	}
	client, err := NewClient(settings.Trilium.URL, token)
	if err != nil {
		return nil, &cli.ExitError{Code: cli.ExitUsage, Err: fmt.Errorf("trilium:bad-url: %w", err)}
	}
	return client, nil
}

type callContext struct {
	ctx     context.Context
	cancel  context.CancelFunc
	ceiling time.Duration
}

func (c *callContext) close() { c.cancel() }

func newCallContext(ctx context.Context, env *cli.Env, kind sys.NetworkKind) (*callContext, error) {
	ceiling, err := sys.NetworkCeiling(env.Getenv, kind)
	if err != nil {
		return nil, &cli.ExitError{Code: cli.ExitUsage, Err: fmt.Errorf("trilium:net-timeout: %w", err)}
	}
	if ceiling == 0 {
		child, cancel := context.WithCancel(ctx)
		return &callContext{ctx: child, cancel: cancel}, nil
	}
	child, cancel := context.WithTimeout(ctx, ceiling)
	return &callContext{ctx: child, cancel: cancel, ceiling: ceiling}, nil
}

func (c *callContext) fail(op string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) || (c.ceiling > 0 && errors.Is(c.ctx.Err(), context.DeadlineExceeded)) {
		return &cli.ExitError{
			Code: cli.ExitFail,
			Err:  fmt.Errorf("trilium:timeout: %s timed out after %s", op, c.ceiling),
		}
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		return &cli.ExitError{Code: cli.ExitFail, Err: fmt.Errorf("trilium:http: %w", httpErr)}
	}
	return &cli.ExitError{Code: cli.ExitFail, Err: fmt.Errorf("trilium:unreachable: %s: %w", op, err)}
}

func decodeJSON(data []byte, dst any, op string) error {
	if err := json.Unmarshal(data, dst); err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: fmt.Errorf("trilium:response: %s: %w", op, err)}
	}
	return nil
}

func writeRawJSON(w io.Writer, raw []byte) error {
	var buf bytes.Buffer
	if err := json.Indent(&buf, bytes.TrimSpace(raw), "", "  "); err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: fmt.Errorf("trilium:response: %w", err)}
	}
	buf.WriteByte('\n')
	if _, err := w.Write(buf.Bytes()); err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: err}
	}
	return nil
}

func formatNoteLine(n note) string {
	s := fmt.Sprintf("%s (%s)", n.Title, n.NoteID)
	if tags := formatLabels(n.Attributes); tags != "" {
		s += " " + tags
	}
	if n.DateCreated != "" {
		s += " -- " + n.DateCreated
	}
	return s
}

func formatNoteHeader(n note) string {
	s := fmt.Sprintf("%s (%s, %s)", n.Title, n.NoteID, n.Type)
	if tags := formatLabels(n.Attributes); tags != "" {
		s += " " + tags
	}
	return s
}

func formatLabels(attrs []attribute) string {
	labels := make([]string, 0, len(attrs))
	for _, attr := range attrs {
		if attr.Type != "label" {
			continue
		}
		label := "#" + attr.Name
		if attr.Value != "" {
			label += "=" + attr.Value
		}
		labels = append(labels, label)
	}
	if len(labels) == 0 {
		return ""
	}
	return "[" + strings.Join(labels, ", ") + "]"
}

func validateDate(date string) error {
	if !datePattern.MatchString(date) {
		return fmt.Errorf("date must be YYYY-MM-DD: %q", date)
	}
	if _, err := time.Parse("2006-01-02", date); err != nil {
		return fmt.Errorf("date must be YYYY-MM-DD: %q", date)
	}
	return nil
}

func badArgs(env *cli.Env, format string, args ...any) error {
	var errOut io.Writer = io.Discard
	if env != nil && env.Stderr != nil {
		errOut = env.Stderr
	}
	fmt.Fprintf(errOut, "cli:bad-args: "+format+"\n", args...)
	return &cli.ExitError{Code: cli.ExitUsage}
}
