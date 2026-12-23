// Package cost turns token counts into US dollars and estimates tokens when a
// provider does not report usage.
package cost

import (
	"math"
	"strings"
	"unicode/utf8"

	"github.com/revanth0109/llm-gateway/internal/config"
)

type Pricing struct {
	InputPerMillion  float64
	OutputPerMillion float64
}

type Calculator struct {
	pricing map[string]Pricing
	models  map[string]config.ModelConfig
}

func New(models map[string]config.ModelConfig) *Calculator {
	p := make(map[string]Pricing, len(models))
	for k, m := range models {
		p[k] = Pricing{InputPerMillion: m.InputPrice, OutputPerMillion: m.OutputPrice}
	}
	return &Calculator{pricing: p, models: models}
}

func (c *Calculator) Price(modelKey string) (Pricing, bool) {
	p, ok := c.pricing[modelKey]
	return p, ok
}

// Cost returns the price of a call in USD.
func (c *Calculator) Cost(modelKey string, inputTokens, outputTokens int) float64 {
	p, ok := c.pricing[modelKey]
	if !ok {
		return 0
	}
	return float64(inputTokens)/1e6*p.InputPerMillion +
		float64(outputTokens)/1e6*p.OutputPerMillion
}

// EstimateTokens is a cheap approximation: about four characters per token,
// at least one token for any non-empty text.
func EstimateTokens(text string) int {
	if text == "" {
		return 0
	}
	n := utf8.RuneCountInString(text)
	t := int(math.Ceil(float64(n) / 4.0))
	if t == 0 {
		t = 1
	}
	return t
}

// EstimateMessages approximates the prompt tokens of a chat request.
func EstimateMessages(parts []string) int {
	return EstimateTokens(strings.Join(parts, "\n"))
}
