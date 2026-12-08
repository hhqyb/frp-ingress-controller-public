package main

import (
	"slices"
	"testing"
)

func TestParseSettings(t *testing.T) {
	cfg, err := parseSettings("", "k8s.example.com", "prod, demo ,prod")
	if err != nil || cfg.className != "frp" || !slices.Equal(cfg.namespaces, []string{"demo", "prod"}) {
		t.Fatalf("unexpected parse: %+v, %v", cfg, err)
	}
	for _, tt := range [][3]string{{"frp", "", "app"}, {"frp", "*.example.com", "app"}, {"FRP", "example.com", "app"},
		{"frp", "example.com", ""}, {"frp", "example.com", "app,"}, {"frp", "example.com", "*"}, {"frp", "127.0.0.1", "app"}} {
		if _, err := parseSettings(tt[0], tt[1], tt[2]); err == nil {
			t.Errorf("accepted bad config %v", tt)
		}
	}
}
