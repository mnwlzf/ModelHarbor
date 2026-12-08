package domain

import "testing"

// Every key issued before model-level authorization has no models list, and a
// `models: []` sent by an explicit "no restriction" form means the same thing:
// the key may reach any route.
func TestRouteAllowedWithoutModelsIsUnrestricted(t *testing.T) {
	for _, p := range []KeyPolicy{{}, {Models: []string{}}} {
		for _, route := range []Route{{Name: "deepseek-chat"}, {Name: "qwen-max"}, {Name: ""}} {
			if !p.RouteAllowed(route) {
				t.Fatalf("empty models must allow every route: %+v %+v", p, route)
			}
		}
	}
}

// A non-empty list is an exact allow-list: no prefix, suffix or case folding,
// because a route name is the model identity the client sends.
func TestRouteAllowedMatchesExactRouteNames(t *testing.T) {
	p := KeyPolicy{Models: []string{"deepseek-chat", "qwen-max"}}
	for _, name := range []string{"deepseek-chat", "qwen-max"} {
		if !p.RouteAllowed(Route{Name: name}) {
			t.Fatalf("%q granted but rejected", name)
		}
	}
	for _, name := range []string{"", "deepseek", "deepseek-chat-plus", "DeepSeek-Chat", "qwen"} {
		if p.RouteAllowed(Route{Name: name}) {
			t.Fatalf("%q not granted but allowed", name)
		}
	}
}
