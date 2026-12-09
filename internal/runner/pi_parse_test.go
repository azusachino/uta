package runner

import (
	"strconv"
	"strings"
	"testing"
)

const piSessionHeader = `{"type":"session","version":3,"id":"6f1c","timestamp":"2026-12-07T10:00:00.000Z","cwd":"/workspace"}`

// assistantMessage builds one message_end record for a completed assistant turn.
func assistantMessage(stopReason, errorMessage string, totalTokens int64, content string) string {
	err := ""
	if errorMessage != "" {
		err = `,"errorMessage":` + quote(errorMessage)
	}
	return `{"type":"message_end","message":{"role":"assistant","content":` + content +
		`,"api":"openai-responses","provider":"gateway","model":"opencode-go/deepseek-v4.1-flash",` +
		`"usage":{"input":2000,"output":104,"totalTokens":` + strconv.FormatInt(totalTokens, 10) + `},"stopReason":` + quote(stopReason) + err +
		`,"timestamp":1765101600000}}`
}

func TestParsePiEventsNormalRun(t *testing.T) {
	stream := strings.Join([]string{
		piSessionHeader,
		`{"type":"agent_start"}`,
		`{"type":"message_start","message":{"role":"user","content":"Count to three","timestamp":1765101600000}}`,
		`{"type":"message_end","message":{"role":"user","content":"Count to three","timestamp":1765101600000}}`,
		`{"type":"message_start","message":{"role":"assistant","content":[],"stopReason":"pending","timestamp":1765101600000}}`,
		`{"type":"message_update","usage":{"input":2000,"output":50,"totalTokens":2050},"assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"one"}}`,
		`{"type":"tool_execution_start","toolCallId":"call_1","toolName":"read","args":{"path":"a.txt"}}`,
		`{"type":"tool_execution_end","toolCallId":"call_1","toolName":"read","result":{"content":[]},"isError":false}`,
		assistantMessage("toolUse", "", 2050, `[{"type":"text","text":"Let me look."},{"type":"toolCall","id":"call_1","name":"read","arguments":{}}]`),
		`{"type":"message_start","message":{"role":"assistant","content":[],"stopReason":"pending","timestamp":1765101600000}}`,
		assistantMessage("stop", "", 120, `[{"type":"text","text":"One, two, three."}]`),
		`{"type":"agent_end","messages":[],"willRetry":false}`,
		`{"type":"agent_settled","aborted":false}`,
	}, "\n")

	got := ParsePiEvents([]byte(stream))
	if got.FinalText != "One, two, three." {
		t.Fatalf("final text = %q", got.FinalText)
	}
	if got.TotalTokens != 2170 {
		t.Fatalf("tokens = %d, want the two turns summed (2170)", got.TotalTokens)
	}
	if got.StopReason != "stop" {
		t.Fatalf("stop reason = %q", got.StopReason)
	}
	if got.Provider != "gateway" || got.Model != "opencode-go/deepseek-v4.1-flash" {
		t.Fatalf("provider/model = %q/%q", got.Provider, got.Model)
	}
	if got.ToolCalls != 1 {
		t.Fatalf("tool calls = %d, want 1", got.ToolCalls)
	}
	if got.IsRateLimited || got.ErrorMessage != "" {
		t.Fatalf("clean run reported error %q (rate limited %v)", got.ErrorMessage, got.IsRateLimited)
	}
}

func TestParsePiEventsRateLimit(t *testing.T) {
	stream := strings.Join([]string{
		piSessionHeader,
		`{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":2000,"errorMessage":"429 Too Many Requests"}`,
		`{"type":"message_start","message":{"role":"assistant","content":[],"stopReason":"pending","timestamp":1765101600000}}`,
		`{"type":"message_update","usage":{"input":900,"output":0,"totalTokens":900},"assistantMessageEvent":{"type":"error","reason":"error","error":"429 Too Many Requests"}}`,
		assistantMessage("error", "429 Too Many Requests: rate limit exceeded for model", 900, `[]`),
		`{"type":"auto_retry_end","success":false,"attempt":1,"finalError":"429 Too Many Requests: rate limit exceeded for model"}`,
		`{"type":"agent_end","messages":[],"willRetry":false}`,
	}, "\n")

	got := ParsePiEvents([]byte(stream))
	if !got.IsRateLimited {
		t.Fatalf("rate limit not detected: %+v", got)
	}
	if !strings.Contains(got.ErrorMessage, "429") {
		t.Fatalf("error message = %q, want the provider text", got.ErrorMessage)
	}
	if got.TotalTokens != 900 {
		t.Fatalf("tokens = %d, want the partial turn counted", got.TotalTokens)
	}
	if got.StopReason != "error" {
		t.Fatalf("stop reason = %q", got.StopReason)
	}
}

func TestParsePiEventsRetryRecovered(t *testing.T) {
	stream := strings.Join([]string{
		piSessionHeader,
		`{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":2000,"errorMessage":"429 Too Many Requests"}`,
		`{"type":"auto_retry_end","success":true,"attempt":2}`,
		`{"type":"message_start","message":{"role":"assistant","content":[],"stopReason":"pending","timestamp":1765101600000}}`,
		assistantMessage("stop", "", 300, `[{"type":"text","text":"recovered"}]`),
	}, "\n")

	got := ParsePiEvents([]byte(stream))
	if got.IsRateLimited || got.ErrorMessage != "" {
		t.Fatalf("a recovered retry must not cool the route: %+v", got)
	}
	if got.FinalText != "recovered" {
		t.Fatalf("final text = %q", got.FinalText)
	}
}

func TestIsRateLimitError(t *testing.T) {
	cases := map[string]bool{
		"429 Too Many Requests":                       true,
		"Error 429: rate_limit_exceeded":              true,
		"You exceeded your current quota":             true,
		"insufficient_quota: please check your plan":  true,
		"RESOURCE_EXHAUSTED: quota metric exhausted":  true,
		"Rate limit reached for gpt-5":                true,
		"resource exhausted":                          true,
		"usage limit reached for this billing period": true,
		"529 overloaded":                              false,
		"context length exceeded":                     false,
		"502 bad gateway":                             false,
		"invalid api key":                             false,
		"":                                            false,
	}
	for text, want := range cases {
		if got := IsRateLimitError(text); got != want {
			t.Errorf("IsRateLimitError(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestParsePiEventsNonRetryableError(t *testing.T) {
	stream := strings.Join([]string{
		piSessionHeader,
		assistantMessage("error", "invalid api key", 0, `[]`),
	}, "\n")
	got := ParsePiEvents([]byte(stream))
	if got.IsRateLimited {
		t.Fatal("an auth error is not a rate limit")
	}
	if got.ErrorMessage != "invalid api key" {
		t.Fatalf("error message = %q", got.ErrorMessage)
	}
}

func TestParsePiEventsEmptyError(t *testing.T) {
	stream := strings.Join([]string{
		piSessionHeader,
		assistantMessage("error", "", 0, `[]`),
	}, "\n")
	got := ParsePiEvents([]byte(stream))
	if got.ErrorMessage == "" {
		t.Fatal("an errored stop with no text must still say something")
	}
	if got.IsRateLimited {
		t.Fatal("an unknown error is not a rate limit")
	}
}

func TestParsePiEventsLastTextWins(t *testing.T) {
	stream := strings.Join([]string{
		piSessionHeader,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"first"}],"usage":{"totalTokens":10},"stopReason":"stop","provider":"gateway","model":"m1"}}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"second"}],"usage":{"totalTokens":12},"stopReason":"stop","provider":"gateway","model":"m1"}}`,
	}, "\n")
	got := ParsePiEvents([]byte(stream))
	if got.FinalText != "second" {
		t.Fatalf("final text = %q, want the last message", got.FinalText)
	}
	if got.TotalTokens != 22 {
		t.Fatalf("tokens = %d, want 22", got.TotalTokens)
	}
}

func TestParsePiEventsMultipleTextBlocks(t *testing.T) {
	stream := `{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"one"},{"type":"text","text":"two"}],"usage":{"totalTokens":5},"stopReason":"stop"}}`
	got := ParsePiEvents([]byte(stream))
	if got.FinalText != "one\ntwo" {
		t.Fatalf("final text = %q", got.FinalText)
	}
}

func TestParsePiEventsToleratesMalformedLines(t *testing.T) {
	stream := strings.Join([]string{
		piSessionHeader,
		`{"type":"agent_start"`,
		``,
		`not json at all`,
		assistantMessage("stop", "", 7, `[{"type":"text","text":"ok"}]`),
	}, "\n")
	got := ParsePiEvents([]byte(stream))
	if got.MalformedLines != 2 {
		t.Fatalf("malformed lines = %d, want 2", got.MalformedLines)
	}
	if got.FinalText != "ok" || got.TotalTokens != 7 {
		t.Fatalf("result = %+v", got)
	}
	if got.Events != 2 {
		t.Fatalf("events = %d, want 2 decodable records", got.Events)
	}
}

func TestParsePiEventsEmptyInput(t *testing.T) {
	got := ParsePiEvents(nil)
	if got != (PiResult{}) {
		t.Fatalf("empty input = %+v, want a zero result", got)
	}
}

func TestParsePiEventsCarriageReturns(t *testing.T) {
	stream := assistantMessage("stop", "", 3, `[{"type":"text","text":"ok"}]`) + "\r\n"
	got := ParsePiEvents([]byte(stream))
	if got.FinalText != "ok" {
		t.Fatalf("final text = %q", got.FinalText)
	}
	if got.MalformedLines != 0 {
		t.Fatalf("malformed = %d, want 0", got.MalformedLines)
	}
}

// quote renders a JSON string with the escaping these fixtures need.
func quote(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}
