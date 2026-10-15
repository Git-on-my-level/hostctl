package judgment

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

// ProviderError contains only the bounded, redacted provider message, never
// request headers, prompt data, or the complete provider response.
type ProviderError struct {
	Message     string `json:"message"`
	RateLimited bool   `json:"rate_limited"`
	ResetAt     string `json:"reset_at,omitempty"`
}

func (e *ProviderError) Error() string { return e.Message }

var resetTime = regexp.MustCompile(`(?i)reset at\s+(\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(?:Z|[+-]\d{2}:\d{2})?)`)
var rateLimitStatus = regexp.MustCompile(`\b429\b`)
var credentialText = regexp.MustCompile(`(?i)(bearer\s+\S+|(?:api[ _-]?key|authorization|token|password|secret)["']?\s*[=:]\s*["']?[^"'\s,;}]+|\b(?:sk-|zai-)[A-Za-z0-9_-]+|https?://\S+)`)

func providerError(raw string) *ProviderError {
	var body struct {
		Error struct {
			Message string          `json:"message"`
			Type    string          `json:"type"`
			Code    json.RawMessage `json:"code"`
		} `json:"error"`
		Message string `json:"message"`
	}
	message := raw
	if json.Unmarshal([]byte(raw), &body) == nil {
		// Do not expose arbitrary response members (which can include credentials).
		message = body.Error.Message
		if message == "" {
			message = body.Message
		}
	}
	lower := strings.ToLower(raw)
	e := &ProviderError{RateLimited: strings.Contains(lower, "rate_limit_error") || rateLimitStatus.MatchString(lower) || string(body.Error.Code) == "1308" || string(body.Error.Code) == `"1308"`}
	if match := resetTime.FindStringSubmatch(message); len(match) > 1 {
		stamp := strings.Replace(match[1], " ", "T", 1)
		parsed, err := time.Parse(time.RFC3339, stamp)
		if err != nil {
			parsed, err = time.ParseInLocation("2006-01-02T15:04:05", stamp, time.Local)
		}
		if err == nil {
			e.ResetAt = parsed.Format(time.RFC3339)
		}
	}
	message = credentialText.ReplaceAllString(message, "[redacted]")
	message = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return ' '
		}
		return r
	}, message)
	if len(message) > 1024 {
		message = string([]rune(message)[:min(256, len([]rune(message)))]) + " [truncated]"
	}
	if strings.TrimSpace(message) == "" {
		message = "publisher provider returned an error"
	}
	e.Message = message
	return e
}
