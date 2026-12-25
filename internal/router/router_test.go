package router

import (
	"testing"

	"github.com/revanth0109/llm-gateway/internal/config"
)

func testConfig() *config.Config {
	cfg := config.Default()
	cfg.Providers = map[string]config.ProviderConfig{"mock": {Type: "mock"}}
	cfg.Models = map[string]config.ModelConfig{
		"cheap":     {Provider: "mock", Model: "cheap", InputPrice: 0.1, OutputPrice: 0.2, ContextWindow: 8000},
		"expensive": {Provider: "mock", Model: "expensive", InputPrice: 3, OutputPrice: 6, ContextWindow: 128000},
		"small":     {Provider: "mock", Model: "small", InputPrice: 0.5, OutputPrice: 1, ContextWindow: 100},
	}
	cfg.Routes = []config.RouteConfig{
		{Name: "fast", Models: []string{"expensive", "cheap"}},
		{Name: "tiny", Models: []string{"small"}},
		{Name: "smart", Models: []string{"expensive"}},
	}
	cfg.Routing = config.RoutingConfig{
		Default:     "fast",
		Strategy:    "priority",
		MaxAttempts: 2,
		Rules:       []config.RuleConfig{{Route: "smart", MinPromptTokens: 1000}},
	}
	cfg.Keys = []config.KeyConfig{{Name: "k", Value: "v"}}
	if err := cfg.Validate(); err != nil {
		panic(err)
	}
	return cfg
}

func TestResolveDefaultKeepsPriority(t *testing.T) {
	r, err := New(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	route, targets, err := r.Resolve("", 10, "hi")
	if err != nil {
		t.Fatal(err)
	}
	if route.Name != "fast" || targets[0].Key != "expensive" {
		t.Fatalf("unexpected route order: %s %v", route.Name, targets)
	}
}

func TestResolveCheapestSortsTargets(t *testing.T) {
	cfg := testConfig()
	cfg.Routing.Strategy = "cheapest"
	r, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, targets, err := r.Resolve("fast", 10, "hi")
	if err != nil {
		t.Fatal(err)
	}
	if targets[0].Key != "cheap" {
		t.Fatalf("want cheap first, got %v", targets)
	}
}

func TestRuleRoutesByPromptSize(t *testing.T) {
	r, err := New(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	route, _, err := r.Resolve("auto", 2000, "long")
	if err != nil {
		t.Fatal(err)
	}
	if route.Name != "smart" {
		t.Fatalf("want smart, got %s", route.Name)
	}
}

func TestContextWindowFilter(t *testing.T) {
	r, err := New(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Resolve("tiny", 200, ""); err == nil {
		t.Fatal("want error for a prompt over the context window")
	}
	_, targets, err := r.Resolve("fast", 120000, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0].Key != "expensive" {
		t.Fatalf("want only the large model, got %v", targets)
	}
}

func TestWeightedRouteRoundRobin(t *testing.T) {
	cfg := testConfig()
	cfg.Models["cheap"] = config.ModelConfig{Provider: "mock", Model: "cheap", InputPrice: 0.1, OutputPrice: 0.2, ContextWindow: 8000, Weight: 1}
	cfg.Models["expensive"] = config.ModelConfig{Provider: "mock", Model: "expensive", InputPrice: 3, OutputPrice: 6, ContextWindow: 128000, Weight: 3}
	cfg.Routes = append(cfg.Routes, config.RouteConfig{Name: "balanced", Strategy: "weighted", Models: []string{"cheap", "expensive"}})
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	r, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for i := 0; i < 4; i++ {
		route, targets, err := r.Resolve("balanced", 10, "hi")
		if err != nil {
			t.Fatal(err)
		}
		if route.Name != "balanced" || len(targets) != 2 {
			t.Fatalf("unexpected: %+v %v", route, targets)
		}
		counts[targets[0].Key]++
	}
	if counts["expensive"] != 3 || counts["cheap"] != 1 {
		t.Fatalf("weighted picks = %v, want expensive 3 and cheap 1", counts)
	}
}

func TestConcreteModelIsSingleTarget(t *testing.T) {
	r, err := New(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	route, targets, err := r.Resolve("cheap", 10, "")
	if err != nil {
		t.Fatal(err)
	}
	if route.Name != "cheap" || len(targets) != 1 || targets[0].Key != "cheap" {
		t.Fatalf("unexpected: %+v %v", route, targets)
	}
	if _, _, err := r.Resolve("nope", 10, ""); err == nil {
		t.Fatal("want error for an unknown model")
	}
}
