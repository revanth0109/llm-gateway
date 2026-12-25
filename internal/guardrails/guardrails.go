// Package guardrails applies cheap, deterministic checks to prompts and
// completions: input size, PII and secret detection with redaction, prompt
// injection heuristics and output policy patterns.
package guardrails

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/revanth0109/llm-gateway/internal/config"
)

type Finding struct {
	Type  string `json:"type"`
	Count int    `json:"count"`
}

type Result struct {
	Text     string
	Findings []Finding
	Blocked  bool
	Reason   string
}

func (r Result) Changed() bool {
	return r.Text != ""
}

type piiRule struct {
	name        string
	re          *regexp.Regexp
	validate    func(string) bool
	placeholder string
}

type Engine struct {
	cfg        config.GuardrailConfig
	pii        []piiRule
	injection  []*regexp.Regexp
	blockedIn  []*regexp.Regexp
	blockedOut []*regexp.Regexp
}

var injectionPatterns = []string{
	`(?i)ignore\s+(all\s+)?(of\s+)?(the\s+)?(previous|prior|above)\s+(instructions|prompts|rules|directions)`,
	`(?i)disregard\s+(all\s+)?(the\s+)?(above|prior|previous|earlier)`,
	`(?i)override\s+(your|the)\s+(rules|instructions|system\s+prompt|guardrails)`,
	`(?i)(reveal|print|show)\s+(me\s+)?(your|the)\s+(system\s+prompt|hidden\s+instructions)`,
	`(?i)you\s+are\s+now\s+(dan|developer\s+mode|unrestricted|jailbroken)`,
	`(?i)\b(do\s+anything\s+now|jailbreak|developer\s+mode\s+enabled)\b`,
	`(?i)system\s*(prompt)?\s*(:|is)\s*you\s+are`,
}

var blockedOutputDefaults = []string{
	`(?i)system\s*prompt\s*:`,
	`-----BEGIN [A-Z ]*PRIVATE KEY-----`,
}

func New(cfg config.GuardrailConfig) (*Engine, error) {
	e := &Engine{cfg: cfg}

	all := []piiRule{
		{name: "email", placeholder: "[REDACTED_EMAIL]",
			re: regexp.MustCompile(`\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b`)},
		{name: "ssn", placeholder: "[REDACTED_SSN]",
			re: regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)},
		{name: "credit_card", placeholder: "[REDACTED_CARD]",
			re:       regexp.MustCompile(`\b(?:\d[ -]?){12,18}\d\b`),
			validate: validCard},
		{name: "phone", placeholder: "[REDACTED_PHONE]",
			re: regexp.MustCompile(`(^|[^\d])(\+?\d{1,3}[ .-]?)?\(?\d{3}\)?[ .-]?\d{3}[ .-]?\d{4}($|[^\d])`)},
		{name: "api_key", placeholder: "[REDACTED_SECRET]",
			re: regexp.MustCompile(`\b(sk-[A-Za-z0-9_\-]{16,}|AKIA[0-9A-Z]{16}|gh[pous]_[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9\-]{10,}|AIza[0-9A-Za-z_\-]{35}|eyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,})\b`)},
		{name: "private_key", placeholder: "[REDACTED_PRIVATE_KEY]",
			re: regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`)},
	}

	wanted := map[string]bool{}
	for _, name := range cfg.PIIEntities {
		wanted[strings.ToLower(name)] = true
	}
	for _, r := range all {
		if wanted[r.name] {
			e.pii = append(e.pii, r)
		}
	}

	var err error
	if e.injection, err = compileAll(injectionPatterns); err != nil {
		return nil, err
	}
	if e.blockedIn, err = compileAll(cfg.BlockedInputPatterns); err != nil {
		return nil, fmt.Errorf("guardrails.blocked_input_patterns: %w", err)
	}
	patterns := cfg.BlockedOutputPatterns
	if len(patterns) == 0 {
		patterns = blockedOutputDefaults
	}
	if e.blockedOut, err = compileAll(patterns); err != nil {
		return nil, fmt.Errorf("guardrails.blocked_output_patterns: %w", err)
	}
	return e, nil
}

func compileAll(patterns []string) ([]*regexp.Regexp, error) {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, p := range patterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("bad pattern %q: %w", p, err)
		}
		out = append(out, re)
	}
	return out, nil
}

// InspectInput checks a single prompt text and returns the text to forward.
func (e *Engine) InspectInput(text string) Result {
	res := Result{Text: text}
	if !e.cfg.Enabled {
		return res
	}

	if max := e.cfg.MaxInputChars; max > 0 && len(text) > max {
		return Result{Text: text, Blocked: true, Reason: fmt.Sprintf("input has %d characters, limit is %d", len(text), max)}
	}

	for _, re := range e.injection {
		if n := len(re.FindAllString(text, -1)); n > 0 {
			res.Findings = append(res.Findings, Finding{Type: "prompt_injection", Count: n})
			if e.cfg.BlockPromptInjection {
				res.Blocked = true
				res.Reason = "prompt injection pattern detected"
				return res
			}
			break
		}
	}
	for _, re := range e.blockedIn {
		if re.MatchString(text) {
			return Result{Text: text, Blocked: true, Reason: "blocked input pattern matched"}
		}
	}

	if e.cfg.PIIAction == "allow" {
		return res
	}
	redacted, counts := e.redact(text, e.pii)
	if len(counts) == 0 {
		return res
	}
	for name, n := range counts {
		res.Findings = append(res.Findings, Finding{Type: name, Count: n})
	}
	if e.cfg.PIIAction == "block" {
		res.Blocked = true
		res.Reason = "sensitive data detected: " + strings.Join(keys(counts), ", ")
		return res
	}
	res.Text = redacted
	return res
}

// InspectOutput redacts sensitive data in a completion and blocks responses
// that match the output policy patterns.
func (e *Engine) InspectOutput(text string) Result {
	res := Result{Text: text}
	if !e.cfg.Enabled {
		return res
	}
	for _, re := range e.blockedOut {
		if re.MatchString(text) {
			return Result{Text: text, Blocked: true, Reason: "output policy violation"}
		}
	}
	if e.cfg.RedactOutput && e.cfg.PIIAction != "allow" {
		redacted, counts := e.redact(text, e.pii)
		if len(counts) > 0 {
			res.Text = redacted
			for name, n := range counts {
				res.Findings = append(res.Findings, Finding{Type: "output_" + name, Count: n})
			}
		}
	}
	return res
}

// redact replaces matches and returns the number of replacements per rule.
func (e *Engine) redact(text string, rules []piiRule) (string, map[string]int) {
	counts := map[string]int{}
	out := text
	for _, r := range rules {
		out = r.re.ReplaceAllStringFunc(out, func(match string) string {
			if r.validate != nil && !r.validate(match) {
				return match
			}
			counts[r.name]++
			return r.placeholder
		})
	}
	return out, counts
}

func keys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// validCard applies the Luhn checksum to the digits of a candidate number.
func validCard(s string) bool {
	var digits []int
	for _, r := range s {
		if r >= '0' && r <= '9' {
			digits = append(digits, int(r-'0'))
		}
	}
	if len(digits) < 13 || len(digits) > 19 {
		return false
	}
	sum := 0
	double := false
	for i := len(digits) - 1; i >= 0; i-- {
		d := digits[i]
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return sum%10 == 0
}
