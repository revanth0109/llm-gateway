package cost

import (
	"testing"

	"github.com/revanth0109/llm-gateway/internal/config"
)

func TestCost(t *testing.T) {
	c := New(map[string]config.ModelConfig{
		"m": {Provider: "p", Model: "m", InputPrice: 2.5, OutputPrice: 10},
	})
	got := c.Cost("m", 1_000_000, 500_000)
	want := 2.5 + 5.0
	if diff := got - want; diff > 1e-9 || diff < -1e-9 {
		t.Fatalf("cost = %v, want %v", got, want)
	}
	if c.Cost("unknown", 100, 100) != 0 {
		t.Fatal("unknown model must cost 0")
	}
}

func TestEstimateTokens(t *testing.T) {
	if EstimateTokens("") != 0 {
		t.Fatal("empty text must be 0 tokens")
	}
	if got := EstimateTokens("abcd"); got != 1 {
		t.Fatalf("want 1, got %d", got)
	}
	if got := EstimateTokens(string(make([]byte, 40))); got != 10 {
		t.Fatalf("want 10, got %d", got)
	}
}
