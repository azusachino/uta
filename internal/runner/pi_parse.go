package runner

import (
	"encoding/json"
	"strings"
)

// PiResult is what the runner extracts from one `pi -p --no-session --mode json
// --no-extensions` run. It is the whole basis for token accounting and for the
// 429/quota stop the ADR requires (2026-12-07 revision, edge cases).
type PiResult struct {
	FinalText      string `json:"final_text"`
	TotalTokens    int64  `json:"total_tokens"`
	StopReason     string `json:"stop_reason,omitempty"`
	Provider       string `json:"provider,omitempty"`
	Model          string `json:"model,omitempty"`
	ToolCalls      int    `json:"tool_calls"`
	IsRateLimited  bool   `json:"is_rate_limited"`
	ErrorMessage   string `json:"error_message,omitempty"`
	Events         int    `json:"events"`
	MalformedLines int    `json:"malformed_lines,omitempty"`
}

// piEvent is the union of the JSONL record shapes the parser reads. Unknown
// fields are ignored, so a pi upgrade adds no parser failure.
type piEvent struct {
	Type         string     `json:"type"`
	Message      *piMessage `json:"message"`
	Usage        *piUsage   `json:"usage"`
	ErrorMessage string     `json:"errorMessage"`
	FinalError   string     `json:"finalError"`
	Success      bool       `json:"success"`
}

type piMessage struct {
	Role         string          `json:"role"`
	Content      json.RawMessage `json:"content"`
	Usage        *piUsage        `json:"usage"`
	StopReason   string          `json:"stopReason"`
	ErrorMessage string          `json:"errorMessage"`
	Provider     string          `json:"provider"`
	Model        string          `json:"model"`
}

type piContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type piUsage struct {
	TotalTokens int64 `json:"totalTokens"`
}

// rateLimitMarkers classify a provider error as a rate-limit or quota stop. A
// 529 "overloaded" is deliberately absent: pi retries it itself, and it is not
// a reason to cool the route down.
var rateLimitMarkers = []string{
	"429",
	"rate limit",
	"rate_limit",
	"rate-limit",
	"ratelimit",
	"too many requests",
	"quota",
	"resource_exhausted",
	"resource exhausted",
	"usage limit",
	"limits reached",
}

// IsRateLimitError reports whether a provider error text names a rate limit or
// an exhausted quota.
func IsRateLimitError(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range rateLimitMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// ParsePiEvents reads the JSONL stream of one pi run. It tolerates a malformed
// line (counted in MalformedLines) because a lane that dies mid-write should
// still report the tokens and the error it managed to emit.
//
// The final assistant text is the last assistant message with text; TotalTokens
// sums every assistant message (each reports its own turn's usage).
func ParsePiEvents(data []byte) PiResult {
	var result PiResult
	var pendingTokens int64
	var lastError string
	sawAssistantError := false

	lines := strings.Split(string(data), "\n")
	for _, raw := range lines {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" {
			continue
		}
		var ev piEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			result.MalformedLines++
			continue
		}
		result.Events++

		switch ev.Type {
		case "tool_execution_start":
			result.ToolCalls++
		case "message_start":
			if ev.Message != nil && ev.Message.Role == "assistant" {
				pendingTokens = 0
			}
		case "message_update":
			if ev.Usage != nil && ev.Usage.TotalTokens > pendingTokens {
				pendingTokens = ev.Usage.TotalTokens
			}
		case "message_end":
			if ev.Message == nil || ev.Message.Role != "assistant" {
				continue
			}
			tokens := pendingTokens
			if ev.Message.Usage != nil && ev.Message.Usage.TotalTokens > tokens {
				tokens = ev.Message.Usage.TotalTokens
			}
			result.TotalTokens += tokens
			pendingTokens = 0
			if text := assistantText(ev.Message.Content); text != "" {
				result.FinalText = text
			}
			if ev.Message.Provider != "" {
				result.Provider = ev.Message.Provider
			}
			if ev.Message.Model != "" {
				result.Model = ev.Message.Model
			}
			if ev.Message.StopReason != "" {
				result.StopReason = ev.Message.StopReason
			}
			if ev.Message.StopReason == "error" && ev.Message.ErrorMessage != "" {
				lastError = ev.Message.ErrorMessage
				sawAssistantError = true
			}
		case "auto_retry_start", "summarization_retry_scheduled":
			// Transient: a later success clears it, a later failure replaces it.
			if ev.ErrorMessage != "" && lastError == "" {
				lastError = ev.ErrorMessage
			}
		case "auto_retry_end":
			if ev.Success {
				lastError = ""
				sawAssistantError = false
				continue
			}
			if ev.FinalError != "" {
				lastError = ev.FinalError
			}
		}
	}
	result.TotalTokens += pendingTokens

	if lastError == "" && result.StopReason == "error" && !sawAssistantError {
		lastError = "pi stopped with stopReason error and no errorMessage"
	}
	result.ErrorMessage = lastError
	result.IsRateLimited = lastError != "" && IsRateLimitError(lastError)
	return result
}

// assistantText joins the text blocks of one assistant message. A message made
// only of tool calls has no text.
func assistantText(content json.RawMessage) string {
	if len(content) == 0 {
		return ""
	}
	var blocks []piContent
	if err := json.Unmarshal(content, &blocks); err != nil {
		return ""
	}
	var parts []string
	for _, block := range blocks {
		if block.Type == "text" && block.Text != "" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}
