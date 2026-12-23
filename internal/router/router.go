// Package router turns a requested model or route name into an ordered list of
// concrete targets, applying content rules, context limits and cost strategy.
package router

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/revanth0109/llm-gateway/internal/config"
)

type Target struct {
	Key           string // key in config.Models
	Provider      string
	Model         string
	Kind          string // chat | embedding | image | audio
	InputPrice    float64
	OutputPrice   float64
	ContextWindow int
	Weight        int
}

type Route struct {
	Name        string
	Description string
	Targets     []Target
}

type Router struct {
	routes        []Route
	byName        map[string]*Route
	models        map[string]Target
	def           string
	rules         []config.RuleConfig
	strategy      string
	routeStrategy map[string]string

	mu      sync.Mutex
	current map[string][]int // weighted round-robin state per route
}

func New(cfg *config.Config) (*Router, error) {
	r := &Router{
		byName:        map[string]*Route{},
		models:        map[string]Target{},
		def:           cfg.Routing.Default,
		rules:         cfg.Routing.Rules,
		strategy:      cfg.Routing.Strategy,
		routeStrategy: map[string]string{},
		current:       map[string][]int{},
	}
	for key, m := range cfg.Models {
		w := m.Weight
		if w <= 0 {
			w = 1
		}
		r.models[key] = Target{
			Key:           key,
			Provider:      m.Provider,
			Model:         m.Model,
			Kind:          m.Kind,
			InputPrice:    m.InputPrice,
			OutputPrice:   m.OutputPrice,
			ContextWindow: m.ContextWindow,
			Weight:        w,
		}
	}
	for _, rc := range cfg.Routes {
		rt := Route{Name: rc.Name, Description: rc.Description}
		if rc.Strategy != "" {
			r.routeStrategy[rc.Name] = rc.Strategy
		}
		for _, mk := range rc.Models {
			t, ok := r.models[mk]
			if !ok {
				return nil, fmt.Errorf("route %q references unknown model %q", rc.Name, mk)
			}
			rt.Targets = append(rt.Targets, t)
		}
		if len(rt.Targets) == 0 {
			return nil, fmt.Errorf("route %q has no targets", rc.Name)
		}
		r.routes = append(r.routes, rt)
	}
	for i := range r.routes {
		r.byName[r.routes[i].Name] = &r.routes[i]
	}
	if _, ok := r.byName[r.def]; !ok {
		return nil, fmt.Errorf("default route %q not found", r.def)
	}
	return r, nil
}

func (r *Router) Routes() []Route { return r.routes }

func (r *Router) DefaultRoute() string { return r.def }

// Resolve picks a route and an ordered, usable target list. An empty or "auto"
// request uses the routing rules. An unknown name is an error.
func (r *Router) Resolve(requested string, promptTokens int, promptText string) (Route, []Target, error) {
	name := strings.TrimSpace(requested)
	auto := name == "" || strings.EqualFold(name, "auto")

	var route Route
	switch {
	case auto:
		route = *r.byName[r.matchRule(promptTokens, promptText)]
	case r.byName[name] != nil:
		route = *r.byName[name]
	default:
		t, ok := r.models[name]
		if !ok {
			return Route{}, nil, fmt.Errorf("unknown model or route %q", name)
		}
		route = Route{Name: name, Targets: []Target{t}}
	}

	if len(route.Targets) == 0 {
		return Route{}, nil, fmt.Errorf("route %q has no targets", route.Name)
	}

	usable := make([]Target, 0, len(route.Targets))
	for _, t := range route.Targets {
		if t.ContextWindow > 0 && promptTokens > t.ContextWindow {
			continue
		}
		usable = append(usable, t)
	}
	if len(usable) == 0 {
		return Route{}, nil, fmt.Errorf("prompt of %d tokens is too large for every model in route %q", promptTokens, route.Name)
	}
	strategy := r.strategy
	if s, ok := r.routeStrategy[route.Name]; ok {
		strategy = s
	}
	switch strategy {
	case "cheapest":
		sort.SliceStable(usable, func(i, j int) bool { return usable[i].InputPrice < usable[j].InputPrice })
	case "weighted":
		usable = r.weightedOrder(route.Name, usable)
	}
	return route, usable, nil
}

// weightedOrder picks the primary target by smooth weighted round-robin, so
// traffic follows the model weights over time. Other targets keep their order
// as the fallback chain.
func (r *Router) weightedOrder(routeName string, targets []Target) []Target {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(targets)
	cur, ok := r.current[routeName]
	if !ok || len(cur) != n {
		cur = make([]int, n)
		r.current[routeName] = cur
	}
	total := 0
	best := 0
	for i, t := range targets {
		cur[i] += t.Weight
		total += t.Weight
		if i == 0 || cur[i] > cur[best] {
			best = i
		}
	}
	cur[best] -= total
	order := make([]Target, 0, n)
	order = append(order, targets[best])
	for i, t := range targets {
		if i != best {
			order = append(order, t)
		}
	}
	return order
}

// matchRule returns the first rule that matches, else the default route.
func (r *Router) matchRule(promptTokens int, promptText string) string {
	lower := strings.ToLower(promptText)
	for _, rule := range r.rules {
		if rule.MinPromptTokens > 0 && promptTokens < rule.MinPromptTokens {
			continue
		}
		if rule.MaxPromptTokens > 0 && promptTokens > rule.MaxPromptTokens {
			continue
		}
		if rule.MaxPromptChars > 0 && len(promptText) > rule.MaxPromptChars {
			continue
		}
		if len(rule.PromptContains) > 0 {
			hit := false
			for _, s := range rule.PromptContains {
				if strings.Contains(lower, strings.ToLower(s)) {
					hit = true
					break
				}
			}
			if !hit {
				continue
			}
		}
		if _, ok := r.byName[rule.Route]; ok {
			return rule.Route
		}
	}
	return r.def
}

// KnownRoute reports whether a name is a route or a concrete model.
func (r *Router) KnownRoute(name string) bool {
	if _, ok := r.byName[name]; ok {
		return true
	}
	_, ok := r.models[name]
	return ok
}
